package main

// Données live pour les commandes du terminal : rien d'inventé, tout vient du cluster
// (VictoriaMetrics, alimenté par node-exporter, cAdvisor, kube-state-metrics et la sonde
// externe du VPS) ou de l'API publique GitHub Actions.
//
//	GET /api/live/top      nœuds (CPU, RAM, load, uptime) + pods les plus gourmands
//	GET /api/live/pods     tous les pods du cluster (kubectl get pods -A)
//	GET /api/live/vms      les VM KVM qui portent le cluster (virsh list)
//	GET /api/live/probe    sonde blackbox du VPS OVHcloud : santé du site vue de dehors
//	GET /api/live/deploys  derniers runs de la CI et étapes du dernier déploiement
//
// Ne sort que des noms de pods, de nœuds et des mesures : ni IP, ni variable, ni secret.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

type row struct {
	M map[string]string
	V float64
}

func (c *vmClient) rows(ctx context.Context, q string) ([]row, error) {
	r, err := c.get(ctx, "/api/v1/query", url.Values{"query": {q}})
	if err != nil {
		return nil, err
	}
	var out []row
	for _, s := range r.Data.Result {
		if len(s.Value) == 2 {
			out = append(out, row{s.Metric, num(s.Value[1])})
		}
	}
	return out, nil
}

type liveAPI struct {
	cfg  config
	vm   *vmClient
	gh   *ghClient
	mu   sync.Mutex
	memo map[string]memoEntry
}

type memoEntry struct {
	at  time.Time
	val any
}

var liveTTL = map[string]time.Duration{"top": 2 * time.Second, "pods": 3 * time.Second, "vms": 10 * time.Second, "probe": 10 * time.Second, "deploys": 5 * time.Minute}

func (a *liveAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	what := r.PathValue("what")
	ttl, ok := liveTTL[what]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "inconnu"})
		return
	}
	if a.vm == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"message": "mode démo : commande live disponible seulement sur le vrai cluster"})
		return
	}
	a.mu.Lock()
	if e, ok := a.memo[what]; ok && time.Since(e.at) < ttl {
		a.mu.Unlock()
		writeJSON(w, http.StatusOK, e.val)
		return
	}
	a.mu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	var val any
	var err error
	switch what {
	case "top":
		val, err = a.top(ctx)
	case "pods":
		val, err = a.pods(ctx)
	case "vms":
		val, err = a.vms(ctx)
	case "probe":
		val, err = a.probe(ctx)
	case "deploys":
		val, err = a.deploys(ctx)
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"message": "source indisponible : " + err.Error()})
		return
	}
	a.mu.Lock()
	a.memo[what] = memoEntry{time.Now(), val}
	a.mu.Unlock()
	writeJSON(w, http.StatusOK, val)
}

// nodeName rattache une série node-exporter (instance=IP:9100) au nom du nœud.
func (a *liveAPI) nodeNames(ctx context.Context) (map[string]string, error) {
	rs, err := a.vm.rows(ctx, `node_uname_info`)
	m := map[string]string{}
	for _, r := range rs {
		m[r.M["instance"]] = r.M["nodename"]
	}
	return m, err
}

type nodeTop struct {
	Name   string     `json:"name"`
	CPU    float64    `json:"cpu"`
	Mem    float64    `json:"mem"`
	Load   [3]float64 `json:"load"`
	Uptime float64    `json:"uptime_s"`
	VCPU   int        `json:"vcpu"`
	MemB   float64    `json:"mem_bytes"`
	Kernel string     `json:"kernel,omitempty"`
}

func (a *liveAPI) nodeStats(ctx context.Context) ([]nodeTop, error) {
	names, err := a.nodeNames(ctx)
	if err != nil {
		return nil, err
	}
	byName := map[string]*nodeTop{}
	get := func(inst string) *nodeTop {
		n := names[inst]
		if n == "" {
			return nil
		}
		if byName[n] == nil {
			byName[n] = &nodeTop{Name: n}
		}
		return byName[n]
	}
	type q struct {
		expr string
		set  func(*nodeTop, row)
	}
	qs := []q{
		{`1 - avg by (instance) (rate(node_cpu_seconds_total{mode="idle"}[1m]))`, func(n *nodeTop, r row) { n.CPU = r.V }},
		{`1 - node_memory_MemAvailable_bytes / node_memory_MemTotal_bytes`, func(n *nodeTop, r row) { n.Mem = r.V }},
		{`node_load1`, func(n *nodeTop, r row) { n.Load[0] = r.V }},
		{`node_load5`, func(n *nodeTop, r row) { n.Load[1] = r.V }},
		{`node_load15`, func(n *nodeTop, r row) { n.Load[2] = r.V }},
		{`time() - node_boot_time_seconds`, func(n *nodeTop, r row) { n.Uptime = r.V }},
		{`count by (instance) (node_cpu_seconds_total{mode="idle"})`, func(n *nodeTop, r row) { n.VCPU = int(r.V) }},
		{`node_memory_MemTotal_bytes`, func(n *nodeTop, r row) { n.MemB = r.V }},
		{`node_uname_info`, func(n *nodeTop, r row) { n.Kernel = r.M["release"] }},
	}
	res := make([][]row, len(qs))
	errs := make([]error, len(qs))
	var wg sync.WaitGroup
	for i := range qs {
		wg.Add(1)
		go func() { defer wg.Done(); res[i], errs[i] = a.vm.rows(ctx, qs[i].expr) }()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	for i, rs := range res {
		for _, r := range rs {
			if n := get(r.M["instance"]); n != nil {
				qs[i].set(n, r)
			}
		}
	}
	var out []nodeTop
	for _, n := range byName {
		out = append(out, *n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

type podTop struct {
	NS   string  `json:"ns"`
	Pod  string  `json:"pod"`
	Node string  `json:"node"`
	CPU  float64 `json:"cpu"` // cœurs
	Mem  float64 `json:"mem_bytes"`
}

func (a *liveAPI) top(ctx context.Context) (any, error) {
	nodes, err := a.nodeStats(ctx)
	if err != nil {
		return nil, err
	}
	cpu, err := a.vm.rows(ctx, `topk(10, sum by (namespace, pod, node) (rate(container_cpu_usage_seconds_total{container!="",pod!=""}[1m])))`)
	if err != nil {
		return nil, err
	}
	mem, err := a.vm.rows(ctx, `sum by (namespace, pod) (container_memory_working_set_bytes{container!="",pod!=""})`)
	if err != nil {
		return nil, err
	}
	mm := map[string]float64{}
	for _, r := range mem {
		mm[r.M["namespace"]+"/"+r.M["pod"]] = r.V
	}
	var pods []podTop
	for _, r := range cpu {
		pods = append(pods, podTop{r.M["namespace"], r.M["pod"], r.M["node"], r.V, mm[r.M["namespace"]+"/"+r.M["pod"]]})
	}
	sort.Slice(pods, func(i, j int) bool { return pods[i].CPU > pods[j].CPU })
	return map[string]any{"nodes": nodes, "pods": pods, "at": time.Now().UTC()}, nil
}

type podRow struct {
	NS       string  `json:"ns"`
	Pod      string  `json:"pod"`
	Node     string  `json:"node"`
	Phase    string  `json:"phase"`
	Ready    int     `json:"ready"`
	Total    int     `json:"total"`
	Restarts int     `json:"restarts"`
	Age      float64 `json:"age_s"`
}

func (a *liveAPI) pods(ctx context.Context) (any, error) {
	qs := []string{
		`kube_pod_info`,
		`kube_pod_status_phase == 1`,
		`sum by (namespace, pod) (kube_pod_container_status_ready)`,
		`count by (namespace, pod) (kube_pod_container_info)`,
		`sum by (namespace, pod) (kube_pod_container_status_restarts_total)`,
		`time() - kube_pod_start_time`,
	}
	res := make([][]row, len(qs))
	errs := make([]error, len(qs))
	var wg sync.WaitGroup
	for i := range qs {
		wg.Add(1)
		go func() { defer wg.Done(); res[i], errs[i] = a.vm.rows(ctx, qs[i]) }()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	k := func(r row) string { return r.M["namespace"] + "/" + r.M["pod"] }
	m := map[string]*podRow{}
	for _, r := range res[0] {
		m[k(r)] = &podRow{NS: r.M["namespace"], Pod: r.M["pod"], Node: r.M["node"], Phase: "Unknown"}
	}
	for i, rs := range res[1:] {
		for _, r := range rs {
			p := m[k(r)]
			if p == nil {
				continue
			}
			switch i {
			case 0:
				p.Phase = r.M["phase"]
			case 1:
				p.Ready = int(r.V)
			case 2:
				p.Total = int(r.V)
			case 3:
				p.Restarts = int(r.V)
			case 4:
				p.Age = r.V
			}
		}
	}
	var out []podRow
	for _, p := range m {
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].NS != out[j].NS {
			return out[i].NS < out[j].NS
		}
		return out[i].Pod < out[j].Pod
	})
	return map[string]any{"pods": out}, nil
}

func (a *liveAPI) vms(ctx context.Context) (any, error) {
	nodes, err := a.nodeStats(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"vms": nodes, "host": "serveur perso · Debian 12 · KVM/libvirt · Terraform"}, nil
}

func (a *liveAPI) probe(ctx context.Context) (any, error) {
	const sel = `{job="portfolio-external"}`
	out := map[string]any{"location": "VPS OVHcloud, Gravelines (GRA11)", "target": "https://thrallweb.fr/healthz", "interval_s": 30}
	scalars := map[string]string{
		"up":          `probe_success` + sel,
		"status_code": `probe_http_status_code` + sel,
		"duration_s":  `probe_duration_seconds` + sel,
		"cert_expiry": `probe_ssl_earliest_cert_expiry` + sel,
		"avail_24h":   `avg_over_time(probe_success` + sel + `[24h])`,
		"avail_30d":   `avg_over_time(probe_success` + sel + `[30d])`,
		"last_seen":   `timestamp(probe_success` + sel + `)`,
	}
	var mu sync.Mutex
	var errs []error
	var wg sync.WaitGroup
	for k, q := range scalars {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := a.vm.scalar(ctx, q)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			out[k] = v
		}()
	}
	wg.Add(2)
	go func() {
		defer wg.Done()
		rs, err := a.vm.rows(ctx, `probe_http_duration_seconds`+sel)
		ph := map[string]float64{}
		for _, r := range rs {
			ph[r.M["phase"]] = r.V
		}
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			errs = append(errs, err)
		}
		out["phases"] = ph
	}()
	go func() {
		defer wg.Done()
		sp, err := a.vm.series(ctx, `probe_duration_seconds`+sel, time.Hour, 2*time.Minute)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			errs = append(errs, err)
		}
		out["spark"] = sp
	}()
	wg.Wait()
	return out, errors.Join(errs...)
}

// ---------- CI : API publique GitHub Actions (sans jeton, requêtes conditionnelles) ----------

type ghClient struct {
	repo string // owner/name
	http *http.Client
	mu   sync.Mutex
	etag map[string]string
	body map[string][]byte
}

func newGHClient(repoURL string) *ghClient {
	repo := strings.TrimPrefix(strings.TrimSuffix(repoURL, "/"), "https://github.com/")
	return &ghClient{repo: repo, http: &http.Client{Timeout: 4 * time.Second}, etag: map[string]string{}, body: map[string][]byte{}}
}

// get renvoie la dernière réponse connue : un 304 ne consomme pas le quota anonyme (60/h).
func (g *ghClient) get(ctx context.Context, path string, out any) error {
	u := "https://api.github.com/repos/" + g.repo + path
	req, _ := http.NewRequestWithContext(ctx, "GET", u, nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "portfolio-status")
	g.mu.Lock()
	if e := g.etag[u]; e != "" {
		req.Header.Set("If-None-Match", e)
	}
	g.mu.Unlock()
	resp, err := g.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	g.mu.Lock()
	defer g.mu.Unlock()
	switch resp.StatusCode {
	case http.StatusNotModified:
	case http.StatusOK:
		var b json.RawMessage
		if err := json.NewDecoder(resp.Body).Decode(&b); err != nil {
			return err
		}
		g.body[u], g.etag[u] = b, resp.Header.Get("ETag")
	default:
		if g.body[u] == nil {
			return fmt.Errorf("github: %d", resp.StatusCode)
		}
	}
	return json.Unmarshal(g.body[u], out)
}

type ghRun struct {
	ID         int64     `json:"id"`
	SHA        string    `json:"head_sha"`
	Title      string    `json:"display_title"`
	Event      string    `json:"event"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	Created    time.Time `json:"created_at"`
	Updated    time.Time `json:"updated_at"`
	URL        string    `json:"html_url"`
}

type ghStep struct {
	Name       string     `json:"name"`
	Conclusion string     `json:"conclusion"`
	Started    *time.Time `json:"started_at"`
	Completed  *time.Time `json:"completed_at"`
}

func (a *liveAPI) deploys(ctx context.Context) (any, error) {
	var runs struct {
		Runs []ghRun `json:"workflow_runs"`
	}
	if err := a.gh.get(ctx, "/actions/workflows/deploy.yml/runs?branch=main&event=push&per_page=6", &runs); err != nil {
		return nil, err
	}
	type step struct {
		Job, Name, Conclusion string
		Seconds               float64
	}
	out := map[string]any{"runs": runs.Runs, "current_sha": a.cfg.GitSHA, "built_at": a.cfg.BuildTime}
	for _, r := range runs.Runs {
		if r.Status != "completed" || r.Conclusion != "success" {
			continue
		}
		var jobs struct {
			Jobs []struct {
				Name  string   `json:"name"`
				Steps []ghStep `json:"steps"`
			} `json:"jobs"`
		}
		if err := a.gh.get(ctx, fmt.Sprintf("/actions/runs/%d/jobs", r.ID), &jobs); err != nil {
			break
		}
		var steps []map[string]any
		for _, j := range jobs.Jobs {
			for _, s := range j.Steps {
				if s.Started == nil || s.Completed == nil || s.Conclusion == "skipped" || strings.HasPrefix(s.Name, "Post ") || s.Name == "Complete job" {
					continue
				}
				steps = append(steps, map[string]any{"job": j.Name, "name": s.Name, "seconds": s.Completed.Sub(*s.Started).Seconds()})
			}
		}
		out["last"] = map[string]any{"run": r, "steps": steps}
		break
	}
	// Côté cluster : création du ReplicaSet le plus récent = début du rollout lancé par Argo CD.
	if t, err := a.vm.scalar(ctx, `max(kube_replicaset_created{namespace="portfolio",replicaset=~"portfolio-.*"})`); err == nil && t > 0 {
		out["rollout_at"] = time.Unix(int64(t), 0).UTC()
	}
	return out, nil
}
