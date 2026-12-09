package main

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestChaosGuard(t *testing.T) {
	src := newDemoSource(config{})
	g := &chaosGuard{cooldown: time.Minute}
	ctx := context.Background()

	if _, code := g.run(ctx, src, "1.1.1.1", ""); code != http.StatusAccepted {
		t.Fatalf("premier chaos : code %d, attendu 202", code)
	}
	if _, code := g.run(ctx, src, "1.1.1.1", ""); code != http.StatusTooManyRequests {
		t.Fatalf("même visiteur : code %d, attendu 429", code)
	}
	g.last = time.Time{} // cooldown global écoulé, mais un pod est encore en réparation
	if _, code := g.run(ctx, src, "2.2.2.2", ""); code != http.StatusConflict {
		t.Fatalf("pendant la réparation : code %d, attendu 409", code)
	}
}

func TestSLOBudget(t *testing.T) {
	s := SLO{Target: 0.999, Availability: 0.9995}
	finishSLO(&s)
	if s.BudgetLeft < 0.49 || s.BudgetLeft > 0.51 {
		t.Fatalf("budget restant %v, attendu ~0.5", s.BudgetLeft)
	}
}
