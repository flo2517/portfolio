package main

// Tout ce qui sert le référencement et la vitesse du site : pages rendues par langue,
// données structurées, sitemap généré, vraie page 404, redirections des doublons,
// compression et en-têtes de cache.

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"html"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"
)

// htmlPages : les pages du site. Chacune est servie en français (/x) et en anglais (/en/x),
// et entre d'elle-même dans le sitemap. index.html est servie sur / et /en/.
var htmlPages = []string{
	"index.html", "terminal.html",
	"cas/index.html", "cas/portfolio.html", "cas/elasticsearch.html", "cas/supervision.html",
	"cas/minio.html", "cas/moosefs.html", "cas/restic.html", "cas/manager.html", "cas/ia-rag.html",
}

var siteURL = strings.TrimRight(env("SITE_URL", "https://thrallweb.fr"), "/")

// pageURL donne le chemin public d'une page dans une langue : index.html → / ou /en/.
func pageURL(f, lang string) string {
	p := "/" + strings.TrimSuffix(f, "index.html")
	if lang == "en" {
		p = "/en" + p
	}
	return p
}

type site struct {
	static   fs.FS
	rendered map[string][]byte // chemin public → page HTML de la langue
	notFound map[string][]byte // langue → page 404
	sitemap  []byte
}

// newSite prépare toutes les pages au démarrage : rien n'est rendu à la requête.
// Le script versionné (sim.js?v=<sha>) change d'URL à chaque build, Cloudflare peut donc le garder longtemps.
func newSite(static fs.FS, sha, buildTime string) *site {
	s := &site{static: static, rendered: map[string][]byte{}, notFound: map[string][]byte{}}
	for _, f := range htmlPages {
		b, err := fs.ReadFile(static, f)
		if err != nil {
			continue
		}
		src := strings.ReplaceAll(string(b), `src="sim.js"`, `src="/sim.js?v=`+sha+`"`)
		for _, lang := range []string{"fr", "en"} {
			out := localize(src, lang)
			out = strings.Replace(out, "<!--#jsonld-->", jsonLD(lang, pageURL(f, lang), buildTime), 1)
			s.rendered[pageURL(f, lang)] = []byte(out)
		}
	}
	for _, lang := range []string{"fr", "en"} {
		s.notFound[lang] = []byte(notFoundPage(lang))
	}
	s.sitemap = sitemap(buildTime)
	return s
}

func (s *site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch {
	case s.rendered[p+"/"] != nil: // /en, /cas, /en/cas
		http.Redirect(w, r, p+"/", http.StatusMovedPermanently)
		return
	case strings.HasSuffix(p, "/index.html") && s.rendered[strings.TrimSuffix(p, "index.html")] != nil: // une seule URL par page
		http.Redirect(w, r, strings.TrimSuffix(p, "index.html"), http.StatusMovedPermanently)
		return
	case p == "/sitemap.xml":
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Write(s.sitemap)
		return
	}
	if b := s.rendered[p]; b != nil {
		en := strings.HasPrefix(p, "/en/")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Language", map[bool]string{true: "en", false: "fr"}[en])
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(b)
		return
	}
	// Fichiers statiques : seulement des fichiers qui existent, jamais une liste de dossier.
	name := strings.TrimPrefix(path.Clean(p), "/")
	if st, err := fs.Stat(s.static, name); err == nil && !st.IsDir() && !strings.HasSuffix(p, "/") {
		w.Header().Set("Cache-Control", cacheFor(r))
		http.ServeFileFS(w, r, s.static, name)
		return
	}
	lang := "fr"
	if strings.HasPrefix(p, "/en/") {
		lang = "en"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex")
	w.WriteHeader(http.StatusNotFound)
	w.Write(s.notFound[lang])
}

// cacheFor : les polices et le script versionné ne changent jamais à URL égale ; le reste
// reste court, car Cloudflare garderait sinon une ancienne version après un déploiement.
func cacheFor(r *http.Request) string {
	p := r.URL.Path
	if strings.HasPrefix(p, "/fonts/") || (p == "/sim.js" && r.URL.Query().Get("v") != "" && r.URL.Query().Get("v") != "dev") {
		return "public, max-age=31536000, immutable"
	}
	return "public, max-age=600"
}

// sitemap liste chaque page dans ses deux langues, avec ses alternatives hreflang.
func sitemap(buildTime string) []byte {
	var lastmod string
	if t, err := time.Parse(time.RFC3339, buildTime); err == nil {
		lastmod = "\n    <lastmod>" + t.UTC().Format("2006-01-02") + "</lastmod>"
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" +
		`<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9" xmlns:xhtml="http://www.w3.org/1999/xhtml">` + "\n")
	for _, f := range htmlPages {
		fr, en := siteURL+pageURL(f, "fr"), siteURL+pageURL(f, "en")
		for _, loc := range []string{fr, en} {
			fmt.Fprintf(&b, "  <url>\n    <loc>%s</loc>%s\n", html.EscapeString(loc), lastmod)
			fmt.Fprintf(&b, "    <xhtml:link rel=\"alternate\" hreflang=\"fr\" href=\"%s\"/>\n", html.EscapeString(fr))
			fmt.Fprintf(&b, "    <xhtml:link rel=\"alternate\" hreflang=\"en\" href=\"%s\"/>\n", html.EscapeString(en))
			fmt.Fprintf(&b, "    <xhtml:link rel=\"alternate\" hreflang=\"x-default\" href=\"%s\"/>\n  </url>\n", html.EscapeString(fr))
		}
	}
	b.WriteString("</urlset>\n")
	return []byte(b.String())
}

// jsonLD décrit la page pour les moteurs : le site, la page de profil et la personne,
// reliés par leurs @id (schema.org ProfilePage, que Google lit pour les profils).
func jsonLD(lang, path, buildTime string) string {
	t := func(fr, en string) string {
		if lang == "en" {
			return en
		}
		return fr
	}
	person := siteURL + "/#person"
	page := map[string]any{
		"@type": "ProfilePage", "@id": siteURL + path + "#page", "url": siteURL + path, "inLanguage": lang,
		"name":       t("Florian Jeandenans · Ingénieur systèmes, SRE et DevOps", "Florian Jeandenans · Systems engineer, SRE and DevOps"),
		"isPartOf":   map[string]string{"@id": siteURL + "/#website"},
		"mainEntity": map[string]string{"@id": person},
		"about":      map[string]string{"@id": person},
	}
	if tm, err := time.Parse(time.RFC3339, buildTime); err == nil {
		page["dateModified"] = tm.UTC().Format(time.RFC3339)
	}
	graph := []any{
		map[string]any{"@type": "WebSite", "@id": siteURL + "/#website", "url": siteURL + "/", "name": "Florian Jeandenans",
			"inLanguage": []string{"fr", "en"}, "publisher": map[string]string{"@id": person}},
		page,
		map[string]any{
			"@type": "Person", "@id": person, "name": "Florian Jeandenans", "givenName": "Florian", "familyName": "Jeandenans",
			"url": siteURL + "/", "image": siteURL + "/og.png",
			"jobTitle": t("Ingénieur systèmes et réseau, SRE et DevOps", "Systems and network engineer, SRE and DevOps"),
			"description": t("Ingénieur systèmes et réseau, SRE et DevOps, secteur Genève et Haute-Savoie. J'exploite 90 serveurs physiques et 310 VM pour des hébergements critiques ; ce portfolio tourne sur mon propre cluster Kubernetes.",
				"Systems and network engineer, SRE and DevOps, Geneva and Haute-Savoie area. I run 90 physical servers and 310 virtual machines for critical hosting; this portfolio runs on my own Kubernetes cluster."),
			"email":         "mailto:florianjeandenans@thrallweb.fr",
			"worksFor":      map[string]string{"@type": "Organization", "name": "SKINsoft"},
			"alumniOf":      map[string]string{"@type": "CollegeOrUniversity", "name": "Université de Franche-Comté"},
			"knowsLanguage": []string{"fr", "en"},
			"knowsAbout": []string{"Linux", "Debian", "Kubernetes", "k3s", "Argo CD", "GitOps", "Ansible", "Terraform", "KVM", "libvirt",
				"Elasticsearch", "MinIO", "MooseFS", "restic", "pfSense", "keepalived", "nginx", "VictoriaMetrics", "Grafana", "Cloudflare",
				"vLLM", "RAG", "Site Reliability Engineering", "DevOps", "ISO 27001"},
			"sameAs": []string{"https://www.linkedin.com/in/florian-jeandenans-a22a30205", "https://github.com/flo2517"},
		},
	}
	b, _ := json.Marshal(map[string]any{"@context": "https://schema.org", "@graph": graph})
	// json.Marshal échappe déjà <, > et & : le bloc ne peut pas fermer la balise script.
	return `<script type="application/ld+json">` + string(b) + `</script>`
}

func notFoundPage(lang string) string {
	t := func(fr, en string) string {
		if lang == "en" {
			return en
		}
		return fr
	}
	home := t("/", "/en/")
	return `<!DOCTYPE html>
<html lang="` + lang + `">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex">
<title>` + t("Page introuvable · Florian Jeandenans", "Page not found · Florian Jeandenans") + `</title>
<link rel="icon" href="/favicon.svg" type="image/svg+xml">
<meta name="theme-color" content="#1240e0">
<style>
@font-face{font-family:Inter;font-weight:400 600;font-display:swap;src:url(/fonts/inter.woff2) format("woff2")}
@font-face{font-family:"Space Grotesk";font-weight:500 600;font-display:swap;src:url(/fonts/space-grotesk.woff2) format("woff2")}
@font-face{font-family:"JetBrains Mono";font-weight:400 600;font-display:swap;src:url(/fonts/jetbrains-mono.woff2) format("woff2")}
body{margin:0;min-height:100vh;display:grid;place-items:center;background:#1240e0;color:#fff;font:17px/1.55 Inter,system-ui,sans-serif;padding:24px;box-sizing:border-box}
main{max-width:620px;width:100%;min-width:0}
pre{margin:0 0 22px;white-space:pre-wrap;font:14px/1.6 "JetBrains Mono",monospace;background:#0b1020;color:#d7def0;padding:16px 18px;border-radius:12px;overflow-x:auto}
pre b{color:#ff7a66;font-weight:600}
h1{font:600 clamp(30px,6vw,46px)/1.08 "Space Grotesk",sans-serif;margin:0 0 12px}
p{margin:0 0 22px;color:#dfe6ff}
nav{display:flex;gap:12px;flex-wrap:wrap}
nav a{color:#fff;font-weight:600;text-decoration:none;border:1px solid rgba(255,255,255,.5);border-radius:10px;padding:10px 16px}
nav a:first-child{background:#fff;color:#1240e0;border-color:#fff}
nav a:hover,nav a:focus-visible{border-color:#fff}
</style>
</head>
<body>
<main>
<pre>$ kubectl get page
<b>Error from server (NotFound)</b>: ` + t("cette page n'existe pas", "this page does not exist") + `</pre>
<h1>` + t("Ce chemin ne mène à aucun pod.", "This path leads to no pod.") + `</h1>
<p>` + t("La page demandée n'existe pas, ou plus. Le reste du cluster, lui, tourne toujours.", "The page you asked for doesn't exist, or no longer does. The rest of the cluster is still running.") + `</p>
<nav><a href="` + home + `">` + t("Retour à l'accueil", "Back to the home page") + `</a><a href="` + home + `#projets">` + t("Projets", "Projects") + `</a><a href="` + home + `terminal.html">Terminal</a></nav>
</main>
</body>
</html>
`
}

// seoHeaders : l'API et la supervision n'ont rien à faire dans un moteur de recherche.
func seoHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if strings.HasPrefix(p, "/api/") || p == "/metrics" || p == "/healthz" || p == "/readyz" {
			w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		}
		h.ServeHTTP(w, r)
	})
}

// compress envoie en gzip le texte (HTML, JS, JSON, SVG, XML) aux navigateurs qui l'acceptent.
// Cloudflare recompresse en Brotli vers le visiteur ; entre lui et le cluster, c'est déjà 4 à 5 fois moins.
func compress(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") || r.Header.Get("Range") != "" || r.URL.Path == "/metrics" {
			h.ServeHTTP(w, r)
			return
		}
		gw := &gzipWriter{ResponseWriter: w}
		defer gw.close()
		h.ServeHTTP(gw, r)
	})
}

var gzPool = sync.Pool{New: func() any { g, _ := gzip.NewWriterLevel(nil, gzip.DefaultCompression); return g }}

type gzipWriter struct {
	http.ResponseWriter
	gz      *gzip.Writer
	decided bool
}

func compressible(ct string) bool {
	ct = strings.ToLower(ct)
	for _, p := range []string{"text/", "application/json", "application/javascript", "application/xml", "image/svg+xml"} {
		if strings.HasPrefix(ct, p) {
			return true
		}
	}
	return false
}

func (w *gzipWriter) WriteHeader(code int) {
	if !w.decided {
		w.decided = true
		h := w.Header()
		h.Add("Vary", "Accept-Encoding")
		if code >= 200 && code != http.StatusNoContent && code != http.StatusNotModified &&
			h.Get("Content-Encoding") == "" && compressible(h.Get("Content-Type")) {
			h.Del("Content-Length")
			h.Set("Content-Encoding", "gzip")
			w.gz = gzPool.Get().(*gzip.Writer)
			w.gz.Reset(w.ResponseWriter)
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *gzipWriter) Write(b []byte) (int, error) {
	if !w.decided {
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", http.DetectContentType(b))
		}
		w.WriteHeader(http.StatusOK)
	}
	if w.gz != nil {
		return w.gz.Write(b)
	}
	return w.ResponseWriter.Write(b)
}

func (w *gzipWriter) close() {
	if w.gz != nil {
		w.gz.Close()
		gzPool.Put(w.gz)
	}
}
