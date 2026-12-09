// Backend du portfolio « en prod ».
// Sert le site statique, expose /metrics (format Prometheus) et une petite API :
//
//	GET  /api/status  état live : nœuds, pods, trafic, latence, SLO, dernier déploiement
//	GET  /api/live/{top,pods,vms,probe,deploys}  données réelles des commandes du terminal (live.go)
//	GET  /api/logs          derniers appels publics, anonymisés, fusionnés depuis tous les pods (logs.go)
//	GET|POST /api/load      montée en charge contrôlée pour voir l'autoscaler travailler (load.go)
//	POST /api/chaos?pod=X   évince le pod X qui a servi le visiteur (sinon celui qui répond), via l'API Eviction (respecte le PodDisruptionBudget)
//
// Uniquement la bibliothèque standard : image minuscule, rien à mettre à jour.
package main

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed web
var webFS embed.FS

type config struct {
	Port          string
	VMURL         string // API Prometheus de VictoriaMetrics (vmsingle)
	Namespace     string
	PodName       string
	NodeName      string
	AppSelector   string
	GitSHA        string
	BuildTime     string
	ChaosCooldown time.Duration
	Demo          bool // hors cluster : données simulées
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func loadConfig() config {
	cd, err := time.ParseDuration(env("CHAOS_COOLDOWN", "45s"))
	if err != nil {
		cd = 45 * time.Second
	}
	return config{
		Port:          env("PORT", "8080"),
		VMURL:         strings.TrimRight(env("VM_URL", "http://vmsingle-vmks.monitoring.svc:8428"), "/"),
		Namespace:     env("POD_NAMESPACE", "portfolio"),
		PodName:       env("POD_NAME", "local"),
		NodeName:      env("NODE_NAME", "local"),
		AppSelector:   env("APP_SELECTOR", "app.kubernetes.io/name=portfolio"),
		GitSHA:        env("GIT_SHA", "dev"),
		BuildTime:     env("BUILD_TIME", ""),
		ChaosCooldown: cd,
		Demo:          env("DEMO", "") == "1" || os.Getenv("KUBERNETES_SERVICE_HOST") == "",
	}
}

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	cfg := loadConfig()
	started := time.Now()

	var src statusSource
	var kube *kubeClient
	live := &liveAPI{cfg: cfg, gh: newGHClient(env("REPO_URL", "https://github.com/flo2517/portfolio")), memo: map[string]memoEntry{}}
	if cfg.Demo {
		src = newDemoSource(cfg)
		slog.Info("mode démo : données simulées (pas de cluster détecté)")
	} else {
		var err error
		kube, err = newKubeClient()
		kc := kube
		if err != nil {
			slog.Error("client kubernetes", "err", err)
			os.Exit(1)
		}
		vm := &vmClient{base: cfg.VMURL, http: &http.Client{Timeout: 3 * time.Second}}
		src = &liveSource{cfg: cfg, kube: kc, vm: vm}
		live.vm = vm
	}
	cache := &statusCache{src: src, ttl: 2 * time.Second}
	chaos := &chaosGuard{cooldown: cfg.ChaosCooldown}

	static, _ := fs.Sub(webFS, "web")
	journal := newReqLog(cfg.PodName, cfg.NodeName, static)
	inner := &http.Client{Timeout: 3 * time.Second}
	logs := &logsAPI{log: journal, src: src, cfg: cfg, http: inner}
	load := &loadAPI{cfg: cfg, kube: kube, http: inner, url: env("SERVICE_URL", "http://portfolio."+cfg.Namespace+".svc")}
	mux := http.NewServeMux()
	mux.Handle("GET /", pages(static, cfg.GitSHA, cacheStatic(http.FileServerFS(static))))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if time.Since(started) < 2*time.Second { // laisse le temps au cache de chauffer
			http.Error(w, "warming up", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ready"))
	})
	mux.Handle("GET /metrics", metricsHandler())
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		st, err := cache.get(r.Context())
		if err != nil {
			slog.Warn("status", "err", err)
		}
		st.ServedBy = Served{Pod: cfg.PodName, Node: cfg.NodeName}
		writeJSON(w, http.StatusOK, st)
	})
	mux.Handle("GET /api/live/{what}", live)
	mux.HandleFunc("GET /api/logs", logs.merged)
	mux.HandleFunc("GET /api/logs/local", logs.local)
	mux.HandleFunc("GET /api/load", load.get)
	mux.HandleFunc("POST /api/load", load.post)
	mux.HandleFunc("GET /api/work", work)
	mux.HandleFunc("POST /api/chaos", func(w http.ResponseWriter, r *http.Request) {
		res, code := chaos.run(r.Context(), src, clientIP(r), r.URL.Query().Get("pod"))
		if code == http.StatusAccepted {
			cache.invalidate()
		}
		writeJSON(w, code, res)
	})

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           securityHeaders(instrument(mux, journal)),
		ReadHeaderTimeout: 5 * time.Second,
	}
	// Arrêt propre : sur SIGTERM (éviction, rollout), on termine les requêtes en cours
	// au lieu de les couper. C'est ce qui permet au bouton chaos de viser ce pod-ci.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	go func() {
		<-ctx.Done()
		slog.Info("arrêt demandé, fin des requêtes en cours")
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	slog.Info("écoute", "port", cfg.Port, "pod", cfg.PodName, "sha", cfg.GitSHA)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		slog.Error("serveur", "err", err)
		os.Exit(1)
	}
	slog.Info("arrêté proprement")
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func clientIP(r *http.Request) string {
	if ip := r.Header.Get("CF-Connecting-IP"); ip != "" { // Cloudflare Tunnel
		return ip
	}
	return strings.Split(r.RemoteAddr, ":")[0]
}

// pages sert les pages HTML : / et /terminal.html en français, /en/ et /en/terminal.html en
// anglais (rendues par localize), avec le script versionné (sim.js?v=<sha>) et sans cache :
// Cloudflare garde les .js plusieurs heures, une nouvelle version doit changer d'URL.
func pages(static fs.FS, sha string, next http.Handler) http.Handler {
	rendered := map[string][]byte{}
	for _, f := range []string{"index.html", "terminal.html"} {
		b, err := fs.ReadFile(static, f)
		if err != nil {
			continue
		}
		src := strings.ReplaceAll(string(b), `src="sim.js"`, `src="/sim.js?v=`+sha+`"`)
		rendered["/"+f] = []byte(localize(src, "fr"))
		rendered["/en/"+f] = []byte(localize(src, "en"))
	}
	rendered["/"] = rendered["/index.html"]
	rendered["/en/"] = rendered["/en/index.html"]
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/en" {
			http.Redirect(w, r, "/en/", http.StatusMovedPermanently)
			return
		}
		b, ok := rendered[r.URL.Path]
		if !ok || b == nil {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Language", map[bool]string{true: "en", false: "fr"}[strings.HasPrefix(r.URL.Path, "/en/")])
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(b)
	})
}

func cacheStatic(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=60")
		h.ServeHTTP(w, r)
	})
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		hd.Set("X-Frame-Options", "SAMEORIGIN")
		h.ServeHTTP(w, r)
	})
}

// statusCache évite qu'un pic de visiteurs ne se transforme en pic de requêtes PromQL.
type statusCache struct {
	src statusSource
	ttl time.Duration
	mu  sync.Mutex
	at  time.Time
	val Status
	err error
}

func (c *statusCache) get(ctx context.Context) (Status, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.at) < c.ttl {
		return c.val, c.err
	}
	c.val, c.err = c.src.Status(ctx)
	c.at = time.Now()
	return c.val, c.err
}

func (c *statusCache) invalidate() { c.mu.Lock(); c.at = time.Time{}; c.mu.Unlock() }
