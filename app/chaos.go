package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// chaosGuard limite le bouton chaos. La vraie garantie de disponibilité vient du
// PodDisruptionBudget côté cluster ; ceci évite seulement le spam depuis un même pod.
type chaosGuard struct {
	cooldown time.Duration
	mu       sync.Mutex
	last     time.Time
	perIP    map[string]time.Time
}

type chaosResult struct {
	OK        bool      `json:"ok"`
	Victim    string    `json:"victim,omitempty"`
	Message   string    `json:"message"`
	RetryAt   time.Time `json:"retry_at,omitzero"`
	StartedAt time.Time `json:"started_at,omitzero"`
}

func (g *chaosGuard) run(ctx context.Context, src statusSource, ip, target string) (chaosResult, int) {
	g.mu.Lock()
	if g.perIP == nil {
		g.perIP = map[string]time.Time{}
	}
	now := time.Now()
	if t, ok := g.perIP[ip]; ok && now.Sub(t) < 2*g.cooldown {
		g.mu.Unlock()
		return chaosResult{Message: "doucement : un incident à la fois par visiteur", RetryAt: t.Add(2 * g.cooldown)}, http.StatusTooManyRequests
	}
	if now.Sub(g.last) < g.cooldown {
		g.mu.Unlock()
		return chaosResult{Message: "quelqu'un vient déjà de casser un pod, regardez-le revenir", RetryAt: g.last.Add(g.cooldown)}, http.StatusTooManyRequests
	}
	g.last, g.perIP[ip] = now, now
	for k, t := range g.perIP { // ménage
		if now.Sub(t) > 10*g.cooldown {
			delete(g.perIP, k)
		}
	}
	g.mu.Unlock()

	victim, err := src.Evict(ctx, target)
	switch {
	case errors.Is(err, errHealing):
		return chaosResult{Message: err.Error()}, http.StatusConflict
	case err != nil:
		slog.Error("chaos", "err", err)
		return chaosResult{Message: "l'éviction a échoué (voir les logs)"}, http.StatusBadGateway
	}
	chaosTotal.Add(1)
	slog.Info("chaos: pod évincé", "victim", victim, "ip", ip)
	return chaosResult{OK: true, Victim: victim, StartedAt: now, Message: "vous venez d'évincer le pod qui vous a servi cette page, Kubernetes le recrée"}, http.StatusAccepted
}
