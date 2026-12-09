package main

// Requêtes PromQL/MetricsQL vers VictoriaMetrics (API compatible Prometheus).

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

type vmClient struct {
	base string
	http *http.Client
}

type promResp struct {
	Status string `json:"status"`
	Data   struct {
		Result []struct {
			Metric map[string]string `json:"metric"`
			Value  []any             `json:"value"`
			Values [][]any           `json:"values"`
		} `json:"result"`
	} `json:"data"`
}

func (c *vmClient) get(ctx context.Context, path string, q url.Values) (*promResp, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", c.base+path+"?"+q.Encode(), nil)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("victoriametrics: %w", err)
	}
	defer resp.Body.Close()
	var r promResp
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return nil, err
	}
	if r.Status != "success" {
		return nil, fmt.Errorf("victoriametrics: status %s", r.Status)
	}
	return &r, nil
}

func num(v any) float64 {
	s, _ := v.(string)
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}

func (c *vmClient) scalar(ctx context.Context, q string) (float64, error) {
	r, err := c.get(ctx, "/api/v1/query", url.Values{"query": {q}})
	if err != nil || len(r.Data.Result) == 0 || len(r.Data.Result[0].Value) < 2 {
		return 0, err
	}
	return num(r.Data.Result[0].Value[1]), nil
}

func (c *vmClient) vector(ctx context.Context, q, label string) (map[string]float64, error) {
	r, err := c.get(ctx, "/api/v1/query", url.Values{"query": {q}})
	if err != nil {
		return nil, err
	}
	m := map[string]float64{}
	for _, s := range r.Data.Result {
		if len(s.Value) == 2 {
			m[s.Metric[label]] = num(s.Value[1])
		}
	}
	return m, nil
}

func (c *vmClient) series(ctx context.Context, q string, span, step time.Duration) ([]float64, error) {
	end := time.Now()
	r, err := c.get(ctx, "/api/v1/query_range", url.Values{
		"query": {q},
		"start": {strconv.FormatInt(end.Add(-span).Unix(), 10)},
		"end":   {strconv.FormatInt(end.Unix(), 10)},
		"step":  {strconv.Itoa(int(step.Seconds()))},
	})
	if err != nil || len(r.Data.Result) == 0 {
		return nil, err
	}
	var out []float64
	for _, v := range r.Data.Result[0].Values {
		if len(v) == 2 {
			out = append(out, num(v[1]))
		}
	}
	return out, nil
}
