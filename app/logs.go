package main

// Logs en direct, anonymisés : chaque pod garde ses dernières requêtes publiques en mémoire
// (méthode, route connue, code, durée, pays et datacenter Cloudflare). Jamais d'IP, de
// User-Agent ni de query string. Le navigateur s'étiquette avec un jeton aléatoire
// (en-tête X-Visitor) pour reconnaître ses propres lignes : rien qui permette de l'identifier.
//
//	GET /api/logs        fusion des journaux des 3 pods (ou plus pendant une montée en charge)
//	GET /api/logs/local  journal de ce pod seul, réservé aux appels internes au cluster

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

type logEntry struct {
	T       time.Time `json:"t"`
	Method  string    `json:"m"`
	Path    string    `json:"p"`
	Code    int       `json:"c"`
	Ms      float64   `json:"ms"`
	Pod     string    `json:"pod"`
	Node    string    `json:"node"`
	Country string    `json:"cc,omitempty"`
	Colo    string    `json:"colo,omitempty"`
	Visitor string    `json:"v,omitempty"`
	Load    bool      `json:"load,omitempty"`
}

type reqLog struct {
	mu    sync.Mutex
	buf   []logEntry
	next  int
	full  bool
	pod   string
	node  string
	files fs.FS
	nLoad int
}

const logSize = 300

var (
	reVisitor = regexp.MustCompile(`^[a-f0-9]{8}$`)
	reCC      = regexp.MustCompile(`^[A-Z]{2}$`)
	reColo    = regexp.MustCompile(`^[A-Z]{3}$`)
	knownAPI  = map[string]bool{"/api/status": true, "/api/chaos": true, "/api/load": true, "/api/logs": true, "/api/work": true,
		"/api/live/top": true, "/api/live/pods": true, "/api/live/vms": true, "/api/live/probe": true, "/api/live/deploys": true}
)

func newReqLog(pod, node string, files fs.FS) *reqLog {
	return &reqLog{buf: make([]logEntry, logSize), pod: pod, node: node, files: files}
}

// cleanPath ne laisse passer que des routes connues : un chemin tapé au hasard
// (ou malveillant) devient « (inconnu) » au lieu d'être affiché à tous.
func (l *reqLog) cleanPath(p string) string {
	if p == "/" || p == "/en/" || p == "/sitemap.xml" || knownAPI[p] {
		return p
	}
	if l.files != nil && !strings.Contains(p, "..") {
		if st, err := fs.Stat(l.files, strings.TrimPrefix(strings.TrimPrefix(p, "/en"), "/")); err == nil && !st.IsDir() {
			return p
		}
	}
	return "(inconnu)"
}

func (l *reqLog) record(r *http.Request, code int, d time.Duration) {
	load := r.Header.Get("X-Portfolio-Load") != ""
	ray := r.Header.Get("CF-Ray")
	if !load && ray == "" { // sondes kubelet, scrape vmagent, appels internes : pas du trafic visiteur
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/logs") {
		return // sinon le flux se regarde lui-même
	}
	e := logEntry{T: time.Now().UTC(), Method: r.Method, Path: l.cleanPath(r.URL.Path), Code: code,
		Ms: float64(d.Microseconds()) / 1000, Pod: l.pod, Node: l.node, Load: load}
	if cc := r.Header.Get("CF-IPCountry"); reCC.MatchString(cc) {
		e.Country = cc
	}
	if i := strings.LastIndexByte(ray, '-'); i > 0 && reColo.MatchString(ray[i+1:]) {
		e.Colo = ray[i+1:]
	}
	if v := r.Header.Get("X-Visitor"); reVisitor.MatchString(v) {
		e.Visitor = v
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if load { // la charge générée remplirait le journal : une ligne sur 25
		l.nLoad++
		if l.nLoad%25 != 1 {
			return
		}
	}
	l.buf[l.next] = e
	l.next = (l.next + 1) % logSize
	l.full = l.full || l.next == 0
}

func (l *reqLog) entries() []logEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := l.next
	if l.full {
		n = logSize
	}
	out := make([]logEntry, 0, n)
	if l.full {
		out = append(out, l.buf[l.next:]...)
	}
	return append(out, l.buf[:l.next]...)
}

// logsAPI fusionne les journaux de tous les pods du site.
type logsAPI struct {
	log  *reqLog
	src  statusSource
	cfg  config
	http *http.Client
	mu   sync.Mutex
	at   time.Time
	val  map[string]any
}

func (a *logsAPI) local(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("CF-Ray") != "" {
		http.Error(w, "interne", http.StatusForbidden)
		return
	}
	writeJSON(w, http.StatusOK, a.log.entries())
}

func (a *logsAPI) merged(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if time.Since(a.at) < time.Second && a.val != nil {
		writeJSON(w, http.StatusOK, a.val)
		return
	}
	all := a.log.entries()
	answered := 1
	if ls, ok := a.src.(*liveSource); ok {
		ctx, cancel := context.WithTimeout(r.Context(), 1500*time.Millisecond)
		defer cancel()
		if pods, err := ls.kube.pods(ctx, a.cfg.Namespace, a.cfg.AppSelector); err == nil {
			var mu sync.Mutex
			var wg sync.WaitGroup
			for _, p := range pods {
				if p.Name == a.cfg.PodName || p.ip == "" || !p.Ready {
					continue
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					req, _ := http.NewRequestWithContext(ctx, "GET", "http://"+p.ip+":"+a.cfg.Port+"/api/logs/local", nil)
					resp, err := a.http.Do(req)
					if err != nil {
						return
					}
					defer resp.Body.Close()
					var es []logEntry
					if json.NewDecoder(resp.Body).Decode(&es) == nil {
						mu.Lock()
						all = append(all, es...)
						answered++
						mu.Unlock()
					}
				}()
			}
			wg.Wait()
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].T.Before(all[j].T) })
	if len(all) > 120 {
		all = all[len(all)-120:]
	}
	a.val, a.at = map[string]any{"entries": all, "pods": answered}, time.Now()
	writeJSON(w, http.StatusOK, a.val)
}
