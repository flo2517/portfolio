package main

import (
	"compress/gzip"
	"encoding/json"
	"encoding/xml"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func testSite(t *testing.T) http.Handler {
	t.Helper()
	static, _ := fs.Sub(webFS, "web")
	mux := http.NewServeMux()
	mux.Handle("GET /", newSite(static, "abc1234", "2026-12-17T18:00:00Z"))
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, map[string]int{"ok": 1}) })
	return seoHeaders(compress(mux))
}

func get(h http.Handler, path string, hdr ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestRoutes(t *testing.T) {
	h := testSite(t)
	for _, c := range []struct {
		path     string
		code     int
		location string
		contains string
	}{
		{"/", 200, "", `<html lang="fr"`},
		{"/en/", 200, "", `<html lang="en"`},
		{"/terminal.html", 200, "", "Terminal"},
		{"/en/terminal.html", 200, "", `<html lang="en"`},
		{"/en", 301, "/en/", ""},
		{"/index.html", 301, "/", ""},
		{"/en/index.html", 301, "/en/", ""},
		{"/sim.js?v=abc1234", 200, "", ""},
		{"/fonts/inter.woff2", 200, "", ""},
		{"/fonts/", 404, "", "Ce chemin ne mène à aucun pod."},
		{"/nexiste-pas", 404, "", "Ce chemin ne mène à aucun pod."},
		{"/en/nope", 404, "", "This path leads to no pod."},
		{"/en/sim.js", 404, "", ""},
		{"/robots.txt", 200, "", "Sitemap: https://thrallweb.fr/sitemap.xml"},
		{"/cas/", 200, "", "<h1>Études de cas</h1>"},
		{"/en/cas/", 200, "", "<h1>Case studies</h1>"},
		{"/cas", 301, "/cas/", ""},
		{"/en/cas", 301, "/en/cas/", ""},
		{"/cas/index.html", 301, "/cas/", ""},
		{"/cas/elasticsearch.html", 200, "", "<h2>Le problème</h2>"},
		{"/en/cas/ia-rag.html", 200, "", "<h2>The problem</h2>"},
		{"/cas/style.css", 200, "", "@font-face"},
		{"/cas/nope.html", 404, "", "Ce chemin ne mène à aucun pod."},
	} {
		w := get(h, c.path)
		if w.Code != c.code {
			t.Errorf("%s : code %d, attendu %d", c.path, w.Code, c.code)
		}
		if c.location != "" && w.Header().Get("Location") != c.location {
			t.Errorf("%s : redirige vers %q, attendu %q", c.path, w.Header().Get("Location"), c.location)
		}
		if c.contains != "" && !strings.Contains(w.Body.String(), c.contains) {
			t.Errorf("%s : %q absent", c.path, c.contains)
		}
		if c.code == 404 && w.Header().Get("X-Robots-Tag") != "noindex" {
			t.Errorf("%s : une 404 doit porter noindex", c.path)
		}
	}
	if cc := get(h, "/fonts/inter.woff2").Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("polices : cache %q", cc)
	}
	if cc := get(h, "/sim.js?v=abc1234").Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("script versionné : cache %q", cc)
	}
	if got := get(h, "/api/status").Header().Get("X-Robots-Tag"); !strings.Contains(got, "noindex") {
		t.Errorf("/api : X-Robots-Tag %q", got)
	}
}

// Chaque page : un titre, une description de longueur raisonnable, canonical et hreflang
// cohérents avec l'URL servie, aucune ressource tierce qui bloque le rendu.
func TestPageHeads(t *testing.T) {
	h := testSite(t)
	reTitle := regexp.MustCompile(`<title>([^<]+)</title>`)
	reDesc := regexp.MustCompile(`<meta name="description" content="([^"]+)"`)
	reCanon := regexp.MustCompile(`<link rel="canonical" href="([^"]+)"`)
	for _, f := range htmlPages {
		for _, lang := range []string{"fr", "en"} {
			p := pageURL(f, lang)
			body := get(h, p).Body.String()
			if m := reTitle.FindStringSubmatch(body); m == nil || len(m[1]) < 20 {
				t.Errorf("%s : titre absent ou trop court", p)
			}
			if m := reDesc.FindStringSubmatch(body); m == nil || len([]rune(m[1])) < 70 || len([]rune(m[1])) > 170 {
				t.Errorf("%s : description absente ou hors 70-170 caractères", p)
			}
			if m := reCanon.FindStringSubmatch(body); m == nil || m[1] != siteURL+p {
				t.Errorf("%s : canonical %v, attendu %s", p, m, siteURL+p)
			}
			for _, alt := range []string{`hreflang="fr" href="` + siteURL + pageURL(f, "fr"), `hreflang="en" href="` + siteURL + pageURL(f, "en")} {
				if !strings.Contains(body, alt) {
					t.Errorf("%s : alternative manquante %s", p, alt)
				}
			}
			if strings.Contains(body, "fonts.googleapis.com") {
				t.Errorf("%s : police chargée depuis Google", p)
			}
			if strings.Count(body, "<h1") != 1 {
				t.Errorf("%s : il faut exactement un h1", p)
			}
		}
	}
}

func TestJSONLD(t *testing.T) {
	h := testSite(t)
	re := regexp.MustCompile(`(?s)<script type="application/ld\+json">(.*?)</script>`)
	for _, p := range []string{"/", "/en/"} {
		m := re.FindStringSubmatch(get(h, p).Body.String())
		if m == nil {
			t.Fatalf("%s : pas de JSON-LD", p)
		}
		var v struct {
			Graph []map[string]any `json:"@graph"`
		}
		if err := json.Unmarshal([]byte(m[1]), &v); err != nil {
			t.Fatalf("%s : JSON-LD invalide : %v", p, err)
		}
		types := map[string]bool{}
		for _, n := range v.Graph {
			types[n["@type"].(string)] = true
		}
		for _, want := range []string{"WebSite", "ProfilePage", "Person"} {
			if !types[want] {
				t.Errorf("%s : %s absent du JSON-LD", p, want)
			}
		}
	}
}

func TestSitemap(t *testing.T) {
	w := get(testSite(t), "/sitemap.xml")
	var sm struct {
		URLs []struct {
			Loc     string `xml:"loc"`
			Lastmod string `xml:"lastmod"`
		} `xml:"url"`
	}
	if err := xml.Unmarshal(w.Body.Bytes(), &sm); err != nil {
		t.Fatalf("sitemap invalide : %v", err)
	}
	if len(sm.URLs) != 2*len(htmlPages) {
		t.Fatalf("%d URL, attendu %d", len(sm.URLs), 2*len(htmlPages))
	}
	for _, u := range sm.URLs {
		if u.Lastmod != "2026-12-17" {
			t.Errorf("%s : lastmod %q", u.Loc, u.Lastmod)
		}
		if code := get(testSite(t), strings.TrimPrefix(u.Loc, siteURL)).Code; code != 200 {
			t.Errorf("%s : répond %d", u.Loc, code)
		}
	}
}

func TestCompress(t *testing.T) {
	h := testSite(t)
	plain := get(h, "/").Body.Len()
	w := get(h, "/", "Accept-Encoding", "gzip, br")
	if w.Header().Get("Content-Encoding") != "gzip" || !strings.Contains(w.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("en-têtes : %v", w.Header())
	}
	zipped := w.Body.Len()
	zr, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(zr)
	if len(b) != plain || zipped*2 > plain {
		t.Errorf("décompressé %d octets (attendu %d), compressé %d", len(b), plain, zipped)
	}
	if get(h, "/fonts/inter.woff2", "Accept-Encoding", "gzip").Header().Get("Content-Encoding") != "" {
		t.Error("une police woff2 est déjà compressée")
	}
}
