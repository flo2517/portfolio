package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"strings"
	"sync"
	"time"
)

type Status struct {
	GeneratedAt time.Time `json:"generated_at"`
	Mode        string    `json:"mode"` // live | demo
	Nodes       []Node    `json:"nodes"`
	Pods        []Pod     `json:"pods"`
	Traffic     Traffic   `json:"traffic"`
	SLO         SLO       `json:"slo"`
	Deploy      Deploy    `json:"deploy"`
	ServedBy    Served    `json:"served_by"`
	Errors      []string  `json:"errors,omitempty"`
}

type Node struct {
	Name   string  `json:"name"`
	Ready  bool    `json:"ready"`
	Roles  string  `json:"roles"`
	CPU    float64 `json:"cpu"` // 0..1
	Mem    float64 `json:"mem"` // 0..1
	Pods   int     `json:"pods"`
	Uptime string  `json:"uptime,omitempty"`
}

type Pod struct {
	Name     string    `json:"name"`
	Node     string    `json:"node"`
	Phase    string    `json:"phase"` // Running, Pending, Terminating…
	Ready    bool      `json:"ready"`
	Restarts int       `json:"restarts"`
	Started  time.Time `json:"started"`
	ip       string    // pour fusionner les logs entre pods, jamais exposé
}

type Traffic struct {
	RPS       float64   `json:"rps"`
	P95ms     float64   `json:"p95_ms"`
	ErrorRate float64   `json:"error_rate"` // 0..1 sur 5 min
	Spark     []float64 `json:"spark"`      // req/s, 30 dernières minutes
}

type SLO struct {
	Target       float64 `json:"target"`       // 0.999
	Availability float64 `json:"availability"` // sur 30 jours
	BudgetLeft   float64 `json:"budget_left"`  // 0..1 du budget d'erreur restant
	Window       string  `json:"window"`
}

type Deploy struct {
	SHA     string `json:"sha"`
	BuiltAt string `json:"built_at"`
	RepoURL string `json:"repo_url"`
}

type Served struct {
	Pod  string `json:"pod"`
	Node string `json:"node"`
}

type statusSource interface {
	Status(ctx context.Context) (Status, error)
	Evict(ctx context.Context, target string) (string, error)
}

// ---------- source live : API Kubernetes + VictoriaMetrics ----------

type liveSource struct {
	cfg  config
	kube *kubeClient
	vm   *vmClient
}

const sloTarget = 0.999

func (s *liveSource) Status(ctx context.Context) (Status, error) {
	st := Status{GeneratedAt: time.Now().UTC(), Mode: "live", SLO: SLO{Target: sloTarget, Window: "30j"},
		Deploy: Deploy{SHA: s.cfg.GitSHA, BuiltAt: s.cfg.BuildTime, RepoURL: env("REPO_URL", "")}}
	var errs []error
	var mu sync.Mutex
	fail := func(e error) { mu.Lock(); errs = append(errs, e); mu.Unlock() }
	var wg sync.WaitGroup
	q := func(dst *float64, promql string) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := s.vm.scalar(ctx, promql)
			if err != nil {
				fail(err)
				return
			}
			*dst = v
		}()
	}
	q(&st.Traffic.RPS, `sum(rate(portfolio_http_requests_total[1m]))`)
	q(&st.Traffic.P95ms, `1000 * histogram_quantile(0.95, sum by (le) (rate(portfolio_http_request_duration_seconds_bucket[5m])))`)
	q(&st.Traffic.ErrorRate, `sum(rate(portfolio_http_requests_total{code=~"5.."}[5m])) / sum(rate(portfolio_http_requests_total[5m]))`)
	// Disponibilité vue de l'extérieur (sonde blackbox du VPS) si elle existe, sinon vue serveur.
	q(&st.SLO.Availability, `avg_over_time(probe_success{job="portfolio-external"}[30d]) or (1 - sum(increase(portfolio_http_requests_total{code=~"5.."}[30d])) / sum(increase(portfolio_http_requests_total[30d])))`)
	var cpu, mem map[string]float64
	wg.Add(3)
	go func() {
		defer wg.Done()
		var err error
		if cpu, err = s.vm.vector(ctx, `1 - avg by (instance) (rate(node_cpu_seconds_total{mode="idle"}[2m]))`, "instance"); err != nil {
			fail(err)
		}
	}()
	go func() {
		defer wg.Done()
		var err error
		if mem, err = s.vm.vector(ctx, `1 - node_memory_MemAvailable_bytes / node_memory_MemTotal_bytes`, "instance"); err != nil {
			fail(err)
		}
	}()
	go func() {
		defer wg.Done()
		sp, err := s.vm.series(ctx, `sum(rate(portfolio_http_requests_total[2m]))`, 30*time.Minute, time.Minute)
		if err != nil {
			fail(err)
			return
		}
		st.Traffic.Spark = sp
	}()
	nodes, nerr := s.kube.nodes(ctx)
	pods, perr := s.kube.pods(ctx, s.cfg.Namespace, s.cfg.AppSelector)
	wg.Wait()
	if nerr != nil {
		fail(nerr)
	}
	if perr != nil {
		fail(perr)
	}
	// node-exporter étiquette par instance=IP:9100 ; on rattache à l'IP interne du nœud.
	for i := range nodes {
		for inst, v := range cpu {
			if strings.HasPrefix(inst, nodes[i].ip+":") || inst == nodes[i].Name {
				nodes[i].CPU = v
			}
		}
		for inst, v := range mem {
			if strings.HasPrefix(inst, nodes[i].ip+":") || inst == nodes[i].Name {
				nodes[i].Mem = v
			}
		}
		st.Nodes = append(st.Nodes, nodes[i].Node)
	}
	st.Pods = pods
	for i := range st.Nodes {
		for _, p := range pods {
			if p.Node == st.Nodes[i].Name {
				st.Nodes[i].Pods++
			}
		}
	}
	finishSLO(&st.SLO)
	for _, e := range errs {
		st.Errors = append(st.Errors, e.Error())
	}
	return st, errors.Join(errs...)
}

func finishSLO(s *SLO) {
	if s.Availability == 0 || math.IsNaN(s.Availability) {
		s.Availability = 1
	}
	budget := 1 - s.Target
	s.BudgetLeft = math.Max(0, math.Min(1, 1-(1-s.Availability)/budget))
}

// Evict évince target, le pod que le visiteur voit comme « celui qui l'a servi »
// (le POST peut être routé vers un autre pod que le GET /api/status). Sans cible,
// ou avec un nom inconnu, c'est le pod qui traite la requête qui s'évince lui-même.
func (s *liveSource) Evict(ctx context.Context, target string) (string, error) {
	pods, err := s.kube.pods(ctx, s.cfg.Namespace, s.cfg.AppSelector)
	if err != nil {
		return "", err
	}
	ready, self, found := 0, false, false
	for _, p := range pods {
		if p.Ready && p.Phase == "Running" {
			ready++
			self = self || p.Name == s.cfg.PodName
			found = found || p.Name == target
		}
	}
	if ready < len(pods) || ready < 3 || !self {
		return "", errHealing
	}
	if found { // uniquement un pod du site, prêt : jamais un nom arbitraire
		return target, s.kube.evict(ctx, s.cfg.Namespace, target)
	}
	// Le pod qui sert la requête s'évince lui-même : le visiteur casse « son » pod.
	// La réponse part tout de suite ; le preStop (3 s) puis l'arrêt propre sur SIGTERM
	// laissent le temps aux Endpoints de basculer vers les deux autres pods.
	return s.cfg.PodName, s.kube.evict(ctx, s.cfg.Namespace, s.cfg.PodName)
}

var errHealing = errors.New("le cluster est déjà en train de se réparer, réessayez dans quelques secondes")

// ---------- source démo : pour développer hors cluster ----------

type demoSource struct {
	cfg  config
	mu   sync.Mutex
	pods []Pod
	t0   time.Time
}

func newDemoSource(cfg config) *demoSource {
	d := &demoSource{cfg: cfg, t0: time.Now()}
	for i, n := range []string{"k3s-1", "k3s-2", "k3s-3"} {
		d.pods = append(d.pods, Pod{Name: fmt.Sprintf("portfolio-7c9f6d-%s", randID()), Node: n, Phase: "Running", Ready: true, Started: time.Now().Add(-time.Duration(30+i) * time.Hour)})
	}
	return d
}

func randID() string {
	const a = "bcdfghjklmnpqrstvwxz2456789"
	b := make([]byte, 5)
	for i := range b {
		b[i] = a[rand.IntN(len(a))]
	}
	return string(b)
}

func (d *demoSource) Status(context.Context) (Status, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	// fait progresser les pods remplaçants : Pending -> Running (non prêt) -> prêt
	for i := range d.pods {
		age := now.Sub(d.pods[i].Started)
		switch {
		case d.pods[i].Phase == "Terminating" && age > 4*time.Second:
			d.pods[i].Phase = "gone"
		case d.pods[i].Phase == "Pending" && age > 2*time.Second:
			d.pods[i].Phase = "Running"
		case d.pods[i].Phase == "Running" && !d.pods[i].Ready && age > 6*time.Second:
			d.pods[i].Ready = true
		}
	}
	alive := d.pods[:0]
	for _, p := range d.pods {
		if p.Phase != "gone" {
			alive = append(alive, p)
		}
	}
	d.pods = alive
	sort.Slice(d.pods, func(i, j int) bool { return d.pods[i].Node < d.pods[j].Node })
	t := float64(now.Unix())
	st := Status{GeneratedAt: now.UTC(), Mode: "demo", Pods: append([]Pod(nil), d.pods...),
		Deploy:  Deploy{SHA: d.cfg.GitSHA, BuiltAt: d.cfg.BuildTime},
		SLO:     SLO{Target: sloTarget, Availability: 0.99962, Window: "30j"},
		Traffic: Traffic{RPS: 2.4 + math.Sin(t/40), P95ms: 11 + 3*math.Sin(t/17), ErrorRate: 0}}
	for i := 0; i < 30; i++ {
		st.Traffic.Spark = append(st.Traffic.Spark, 2.2+math.Sin((t-float64(30-i)*60)/400)*1.3+rand.Float64()*0.4)
	}
	for i, n := range []string{"k3s-1", "k3s-2", "k3s-3"} {
		nd := Node{Name: n, Ready: true, Roles: "control-plane,etcd", CPU: 0.12 + 0.05*float64(i) + 0.03*math.Sin(t/9+float64(i)), Mem: 0.41 + 0.04*float64(i)}
		for _, p := range st.Pods {
			if p.Node == n {
				nd.Pods++
			}
		}
		st.Nodes = append(st.Nodes, nd)
	}
	finishSLO(&st.SLO)
	return st, nil
}

func (d *demoSource) Evict(context.Context, string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var idx []int
	for i, p := range d.pods {
		if p.Phase != "Running" || !p.Ready {
			return "", errHealing
		}
		idx = append(idx, i)
	}
	i := idx[rand.IntN(len(idx))]
	victim := d.pods[i].Name
	d.pods[i].Phase, d.pods[i].Ready, d.pods[i].Started = "Terminating", false, time.Now()
	// comme topologySpreadConstraints : le remplaçant va sur le nœud le moins chargé
	best, min := "k3s-1", 99
	for _, n := range []string{"k3s-1", "k3s-2", "k3s-3"} {
		c := 0
		for _, p := range d.pods {
			if p.Node == n && p.Phase != "Terminating" {
				c++
			}
		}
		if c < min {
			best, min = n, c
		}
	}
	d.pods = append(d.pods, Pod{Name: "portfolio-7c9f6d-" + randID(), Node: best, Phase: "Pending", Started: time.Now()})
	return victim, nil
}
