package main

// Bouton « charge le site » : génère 90 s de trafic à l'intérieur du cluster, vers le
// Service du site, pour que l'autoscaler (HPA, 3 à 6 pods) ajoute des pods en direct.
//
// Garde-fous :
//   - une seule session à la fois pour tout le cluster (verrou : un objet Lease Kubernetes),
//     suivie d'un temps de repos pour voir l'autoscaler redescendre ;
//   - débit plafonné (8 workers, ~64 req/s) et durée fixe, quel que soit le nombre de clics ;
//   - /api/work, la route qui consomme du CPU, refuse tout ce qui vient d'Internet ;
//   - le HPA plafonne à 6 pods, et chaque pod a une limite CPU.
//
//	GET  /api/load  état de la session et de l'autoscaler
//	POST /api/load  lance une session (429 avec retry_at si une session est en cours ou récente)

import (
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

const (
	loadRun      = 90 * time.Second
	loadCooldown = 150 * time.Second
	loadWorkers  = 8
	loadPace     = 125 * time.Millisecond // par worker : ~8 req/s
	workBurn     = 12 * time.Millisecond
)

type loadAPI struct {
	cfg  config
	kube *kubeClient // nil en mode démo
	http *http.Client
	url  string
	mu   sync.Mutex
	ip   map[string]time.Time
	demo struct{ start time.Time }
}

type hpaState struct {
	Min       int `json:"min"`
	Max       int `json:"max"`
	Current   int `json:"current"`
	Desired   int `json:"desired"`
	CPU       int `json:"cpu_pct"`
	TargetCPU int `json:"target_pct"`
}

type loadState struct {
	Active  bool      `json:"active"`
	Started time.Time `json:"started_at,omitzero"`
	Ends    time.Time `json:"ends_at,omitzero"`
	RetryAt time.Time `json:"retry_at,omitzero"`
	By      string    `json:"by,omitempty"`
	HPA     *hpaState `json:"hpa,omitempty"`
	Message string    `json:"message,omitempty"`
}

func (a *loadAPI) state(ctx context.Context) loadState {
	var st loadState
	var start time.Time
	if a.kube == nil {
		start = a.demo.start
	} else if l, err := a.kube.getLease(ctx, a.cfg.Namespace, "portfolio-load"); err == nil {
		start, st.By = l.acquired(), l.Spec.Holder
	}
	if !start.IsZero() {
		now := time.Now()
		st.Started, st.Ends = start, start.Add(loadRun)
		st.Active = now.Before(st.Ends)
		if now.Before(start.Add(loadRun + loadCooldown)) {
			st.RetryAt = start.Add(loadRun + loadCooldown)
		}
	}
	if a.kube != nil {
		if h, err := a.kube.hpa(ctx, a.cfg.Namespace, "portfolio"); err == nil {
			st.HPA = h
		}
	}
	return st
}

func (a *loadAPI) get(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.state(r.Context()))
}

func (a *loadAPI) post(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	a.mu.Lock()
	if a.ip == nil {
		a.ip = map[string]time.Time{}
	}
	if t, ok := a.ip[ip]; ok && time.Since(t) < loadRun+loadCooldown {
		a.mu.Unlock()
		st := a.state(r.Context())
		st.Message, st.RetryAt = "une montée en charge par visiteur toutes les 4 minutes", t.Add(loadRun+loadCooldown)
		writeJSON(w, http.StatusTooManyRequests, st)
		return
	}
	a.mu.Unlock()

	ok, until, err := a.acquire(r.Context())
	if err != nil {
		slog.Error("load: verrou", "err", err)
		writeJSON(w, http.StatusBadGateway, loadState{Message: "impossible de prendre le verrou de charge"})
		return
	}
	if !ok {
		st := a.state(r.Context())
		st.RetryAt = until
		st.Message = "une montée en charge est déjà en cours ou vient de se terminer : regardez l'autoscaler"
		writeJSON(w, http.StatusTooManyRequests, st)
		return
	}
	a.mu.Lock()
	a.ip[ip] = time.Now()
	for k, t := range a.ip {
		if time.Since(t) > time.Hour {
			delete(a.ip, k)
		}
	}
	a.mu.Unlock()
	go a.generate()
	slog.Info("load: session lancée", "pod", a.cfg.PodName)
	st := a.state(r.Context())
	st.Message = "90 s de trafic envoyées au site depuis l'intérieur du cluster"
	writeJSON(w, http.StatusAccepted, st)
}

func (a *loadAPI) acquire(ctx context.Context) (bool, time.Time, error) {
	if a.kube == nil {
		a.mu.Lock()
		defer a.mu.Unlock()
		if end := a.demo.start.Add(loadRun + loadCooldown); time.Now().Before(end) {
			return false, end, nil
		}
		a.demo.start = time.Now()
		return true, time.Time{}, nil
	}
	return a.kube.acquireLease(ctx, a.cfg.Namespace, "portfolio-load", a.cfg.PodName, loadRun+loadCooldown)
}

func (a *loadAPI) generate() {
	if a.kube == nil {
		return // en démo, pas de cluster à charger
	}
	ctx, cancel := context.WithTimeout(context.Background(), loadRun)
	defer cancel()
	var wg sync.WaitGroup
	for range loadWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			t := time.NewTicker(loadPace)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					req, _ := http.NewRequestWithContext(ctx, "GET", a.url+"/api/work", nil)
					req.Header.Set("X-Portfolio-Load", "1")
					if resp, err := a.http.Do(req); err == nil {
						resp.Body.Close()
					}
				}
			}
		}()
	}
	wg.Wait()
	slog.Info("load: session terminée")
}

// work brûle ~12 ms de CPU. Refuse le trafic venu d'Internet (en-tête CF-Ray du tunnel).
func work(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("CF-Ray") != "" || r.Header.Get("X-Portfolio-Load") == "" {
		http.Error(w, "réservé au générateur de charge interne", http.StatusForbidden)
		return
	}
	sum := sha256.Sum256([]byte(r.RemoteAddr))
	for start := time.Now(); time.Since(start) < workBurn; {
		sum = sha256.Sum256(sum[:])
	}
	w.Write([]byte{'o', 'k', '\n'})
}

var errConflict = errors.New("conflit")
