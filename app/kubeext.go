package main

// Compléments du client Kubernetes pour la montée en charge :
// un Lease (coordination.k8s.io) sert de verrou commun aux pods, et le HPA est lu
// tel quel. Droits correspondants dans k8s/portfolio/rbac.yaml.

import (
	"context"
	"errors"
	"fmt"
	"time"
)

type httpError struct {
	code int
	msg  string
}

func (e *httpError) Error() string { return fmt.Sprintf("kube %d %s", e.code, e.msg) }

func isCode(err error, code int) bool {
	var h *httpError
	return errors.As(err, &h) && h.code == code
}

type leaseObj struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name            string `json:"name"`
		ResourceVersion string `json:"resourceVersion,omitempty"`
	} `json:"metadata"`
	Spec struct {
		Holder   string `json:"holderIdentity"`
		Acquire  string `json:"acquireTime"`
		Renew    string `json:"renewTime"`
		Duration int    `json:"leaseDurationSeconds"`
	} `json:"spec"`
}

const microTime = "2006-01-02T15:04:05.000000Z07:00"

func (l *leaseObj) acquired() time.Time {
	t, _ := time.Parse(time.RFC3339Nano, l.Spec.Acquire)
	return t
}

func (k *kubeClient) getLease(ctx context.Context, ns, name string) (*leaseObj, error) {
	var l leaseObj
	err := k.do(ctx, "GET", "/apis/coordination.k8s.io/v1/namespaces/"+ns+"/leases/"+name, nil, &l)
	return &l, err
}

// acquireLease prend le verrou s'il est libre ou expiré. La mise à jour porte le
// resourceVersion lu : si deux pods tentent en même temps, l'API en refuse un (409).
func (k *kubeClient) acquireLease(ctx context.Context, ns, name, holder string, d time.Duration) (bool, time.Time, error) {
	now := time.Now().UTC()
	l, err := k.getLease(ctx, ns, name)
	exists := err == nil
	if err != nil && !isCode(err, 404) {
		return false, time.Time{}, err
	}
	if exists {
		if end := l.acquired().Add(time.Duration(l.Spec.Duration) * time.Second); now.Before(end) {
			return false, end, nil
		}
	} else {
		l = &leaseObj{}
		l.Metadata.Name = name
	}
	l.APIVersion, l.Kind = "coordination.k8s.io/v1", "Lease"
	l.Spec.Holder, l.Spec.Duration = holder, int(d.Seconds())
	l.Spec.Acquire, l.Spec.Renew = now.Format(microTime), now.Format(microTime)
	path := "/apis/coordination.k8s.io/v1/namespaces/" + ns + "/leases"
	if exists {
		err = k.do(ctx, "PUT", path+"/"+name, l, nil)
	} else {
		err = k.do(ctx, "POST", path, l, nil)
	}
	if isCode(err, 409) {
		return false, now.Add(d), nil // un autre pod vient de le prendre
	}
	return err == nil, time.Time{}, err
}

func (k *kubeClient) hpa(ctx context.Context, ns, name string) (*hpaState, error) {
	var h struct {
		Spec struct {
			Min     int `json:"minReplicas"`
			Max     int `json:"maxReplicas"`
			Metrics []struct {
				Resource struct {
					Target struct {
						Avg int `json:"averageUtilization"`
					} `json:"target"`
				} `json:"resource"`
			} `json:"metrics"`
		} `json:"spec"`
		Status struct {
			Current int `json:"currentReplicas"`
			Desired int `json:"desiredReplicas"`
			Metrics []struct {
				Resource struct {
					Current struct {
						Avg int `json:"averageUtilization"`
					} `json:"current"`
				} `json:"resource"`
			} `json:"currentMetrics"`
		} `json:"status"`
	}
	if err := k.do(ctx, "GET", "/apis/autoscaling/v2/namespaces/"+ns+"/horizontalpodautoscalers/"+name, nil, &h); err != nil {
		return nil, err
	}
	s := &hpaState{Min: h.Spec.Min, Max: h.Spec.Max, Current: h.Status.Current, Desired: h.Status.Desired}
	if len(h.Spec.Metrics) > 0 {
		s.TargetCPU = h.Spec.Metrics[0].Resource.Target.Avg
	}
	if len(h.Status.Metrics) > 0 {
		s.CPU = h.Status.Metrics[0].Resource.Current.Avg
	}
	return s, nil
}
