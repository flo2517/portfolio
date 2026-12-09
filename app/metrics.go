package main

// Exposition Prometheus écrite à la main (pas de dépendance) :
//   portfolio_http_requests_total{code,route}
//   portfolio_http_request_duration_seconds_bucket{le}
//   portfolio_chaos_evictions_total

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	buckets    = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5}
	mmu        sync.Mutex
	reqCount   = map[[2]string]uint64{}
	bucketHits = make([]uint64, len(buckets)+1)
	durSum     float64
	durCount   uint64
	chaosTotal atomic.Uint64
)

type recorder struct {
	http.ResponseWriter
	code int
}

func (r *recorder) WriteHeader(c int) { r.code = c; r.ResponseWriter.WriteHeader(c) }

func route(p string) string {
	switch {
	case strings.HasPrefix(p, "/api/"):
		return p
	case p == "/healthz" || p == "/readyz" || p == "/metrics":
		return p
	default:
		return "static"
	}
}

func instrument(h http.Handler, journal *reqLog) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := route(r.URL.Path)
		if rt == "/metrics" || rt == "/healthz" || rt == "/readyz" {
			h.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		rec := &recorder{ResponseWriter: w, code: 200}
		h.ServeHTTP(rec, r)
		el := time.Since(start)
		d := el.Seconds()
		journal.record(r, rec.code, el)
		mmu.Lock()
		reqCount[[2]string{strconv.Itoa(rec.code), rt}]++
		i := sort.SearchFloat64s(buckets, d)
		bucketHits[i]++
		durSum += d
		durCount++
		mmu.Unlock()
	})
}

func metricsHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		mmu.Lock()
		defer mmu.Unlock()
		fmt.Fprintln(w, "# TYPE portfolio_http_requests_total counter")
		keys := make([][2]string, 0, len(reqCount))
		for k := range reqCount {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return keys[i][0]+keys[i][1] < keys[j][0]+keys[j][1] })
		for _, k := range keys {
			fmt.Fprintf(w, "portfolio_http_requests_total{code=%q,route=%q} %d\n", k[0], k[1], reqCount[k])
		}
		fmt.Fprintln(w, "# TYPE portfolio_http_request_duration_seconds histogram")
		var cum uint64
		for i, b := range buckets {
			cum += bucketHits[i]
			fmt.Fprintf(w, "portfolio_http_request_duration_seconds_bucket{le=%q} %d\n", strconv.FormatFloat(b, 'g', -1, 64), cum)
		}
		cum += bucketHits[len(buckets)]
		fmt.Fprintf(w, "portfolio_http_request_duration_seconds_bucket{le=\"+Inf\"} %d\n", cum)
		fmt.Fprintf(w, "portfolio_http_request_duration_seconds_sum %g\n", durSum)
		fmt.Fprintf(w, "portfolio_http_request_duration_seconds_count %d\n", durCount)
		fmt.Fprintln(w, "# TYPE portfolio_chaos_evictions_total counter")
		fmt.Fprintf(w, "portfolio_chaos_evictions_total %d\n", chaosTotal.Load())
	})
}
