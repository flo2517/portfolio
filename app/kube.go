package main

// Client Kubernetes minimal : lit le token du ServiceAccount et parle à l'API en HTTPS.
// Droits (voir k8s/apps/portfolio/rbac.yaml) : list pods, create pods/eviction dans le
// namespace du site, list nodes en lecture seule. Rien d'autre.

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"time"
)

const saDir = "/var/run/secrets/kubernetes.io/serviceaccount"

type kubeClient struct {
	base  string
	token string
	http  *http.Client
}

func newKubeClient() (*kubeClient, error) {
	tok, err := os.ReadFile(saDir + "/token")
	if err != nil {
		return nil, err
	}
	ca, err := os.ReadFile(saDir + "/ca.crt")
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	return &kubeClient{
		base:  "https://" + os.Getenv("KUBERNETES_SERVICE_HOST") + ":" + os.Getenv("KUBERNETES_SERVICE_PORT"),
		token: string(bytes.TrimSpace(tok)),
		http:  &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}},
	}, nil
}

func (k *kubeClient) do(ctx context.Context, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, k.base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+k.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := k.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		return errHealing // le PodDisruptionBudget refuse l'éviction
	}
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return &httpError{code: resp.StatusCode, msg: fmt.Sprintf("%s %s: %s", method, path, b)}
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

type nodeWithIP struct {
	Node
	ip string
}

func (k *kubeClient) nodes(ctx context.Context) ([]nodeWithIP, error) {
	var l struct {
		Items []struct {
			Metadata struct {
				Name              string            `json:"name"`
				Labels            map[string]string `json:"labels"`
				CreationTimestamp time.Time         `json:"creationTimestamp"`
			} `json:"metadata"`
			Status struct {
				Addresses  []struct{ Type, Address string } `json:"addresses"`
				Conditions []struct{ Type, Status string }  `json:"conditions"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := k.do(ctx, "GET", "/api/v1/nodes", nil, &l); err != nil {
		return nil, err
	}
	var res []nodeWithIP
	for _, it := range l.Items {
		n := nodeWithIP{Node: Node{Name: it.Metadata.Name, Roles: "worker"}}
		if _, ok := it.Metadata.Labels["node-role.kubernetes.io/control-plane"]; ok {
			n.Roles = "control-plane,etcd"
		}
		for _, c := range it.Status.Conditions {
			if c.Type == "Ready" {
				n.Ready = c.Status == "True"
			}
		}
		for _, a := range it.Status.Addresses {
			if a.Type == "InternalIP" {
				n.ip = a.Address
			}
		}
		res = append(res, n)
	}
	return res, nil
}

func (k *kubeClient) pods(ctx context.Context, ns, selector string) ([]Pod, error) {
	var l struct {
		Items []struct {
			Metadata struct {
				Name              string     `json:"name"`
				DeletionTimestamp *time.Time `json:"deletionTimestamp"`
				CreationTimestamp time.Time  `json:"creationTimestamp"`
			} `json:"metadata"`
			Spec   struct{ NodeName string } `json:"spec"`
			Status struct {
				PodIP             string                          `json:"podIP"`
				Phase             string                          `json:"phase"`
				Conditions        []struct{ Type, Status string } `json:"conditions"`
				ContainerStatuses []struct{ RestartCount int }    `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := k.do(ctx, "GET", "/api/v1/namespaces/"+ns+"/pods?labelSelector="+url.QueryEscape(selector), nil, &l); err != nil {
		return nil, err
	}
	var res []Pod
	for _, it := range l.Items {
		p := Pod{Name: it.Metadata.Name, Node: it.Spec.NodeName, Phase: it.Status.Phase, Started: it.Metadata.CreationTimestamp, ip: it.Status.PodIP}
		if it.Metadata.DeletionTimestamp != nil {
			p.Phase = "Terminating"
		}
		for _, c := range it.Status.Conditions {
			if c.Type == "Ready" {
				p.Ready = c.Status == "True"
			}
		}
		for _, cs := range it.Status.ContainerStatuses {
			p.Restarts += cs.RestartCount
		}
		res = append(res, p)
	}
	return res, nil
}

// evict passe par l'API Eviction (et non un simple DELETE) : le PodDisruptionBudget
// minAvailable=2 garantit qu'on ne peut jamais faire tomber le site avec ce bouton.
func (k *kubeClient) evict(ctx context.Context, ns, pod string) error {
	body := map[string]any{
		"apiVersion": "policy/v1",
		"kind":       "Eviction",
		"metadata":   map[string]string{"name": pod, "namespace": ns},
	}
	return k.do(ctx, "POST", "/api/v1/namespaces/"+ns+"/pods/"+pod+"/eviction", body, nil)
}
