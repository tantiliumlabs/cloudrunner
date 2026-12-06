package scanner

import (
	"context"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/core/domain"
)

type KyvernoScanner struct {
	client dynamic.Interface
}

func NewKyvernoScanner() (*KyvernoScanner, error) {
	cfg, err := restConfigFromEnv()
	if err != nil {
		return nil, err
	}
	client, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("create dynamic client: %w", err)
	}
	return &KyvernoScanner{client: client}, nil
}

// Scan reads PolicyReport/ClusterPolicyReport resources and converts them into
// collector-compatible KyvernoReport payloads grouped by namespace.
func (s *KyvernoScanner) Scan(ctx context.Context) ([]*domain.KyvernoReport, error) {
	gvrs := []schema.GroupVersionResource{
		{Group: "wgpolicyk8s.io", Version: "v1alpha2", Resource: "policyreports"},
		{Group: "wgpolicyk8s.io", Version: "v1beta1", Resource: "policyreports"},
		{Group: "wgpolicyk8s.io", Version: "v1alpha2", Resource: "clusterpolicyreports"},
		{Group: "wgpolicyk8s.io", Version: "v1beta1", Resource: "clusterpolicyreports"},
	}

	items, err := listFirstWorking(ctx, s.client, gvrs)
	if err != nil {
		return nil, err
	}

	byNamespace := make(map[string]*domain.KyvernoReport)
	for _, item := range items {
		ns := item.GetNamespace()
		if strings.TrimSpace(ns) == "" {
			ns = "cluster"
		}
		rep := byNamespace[ns]
		if rep == nil {
			rep = &domain.KyvernoReport{Namespace: ns}
			byNamespace[ns] = rep
		}
		results := extractPolicyResults(item)
		rep.Results = append(rep.Results, results...)
	}

	reports := make([]*domain.KyvernoReport, 0, len(byNamespace))
	for _, rep := range byNamespace {
		if len(rep.Results) == 0 {
			continue
		}
		reports = append(reports, rep)
	}
	return reports, nil
}

func listFirstWorking(ctx context.Context, client dynamic.Interface, gvrs []schema.GroupVersionResource) ([]unstructured.Unstructured, error) {
	unsupportedCount := 0
	for _, gvr := range gvrs {
		list, err := client.Resource(gvr).Namespace("").List(ctx, metav1.ListOptions{})
		if err == nil {
			return list.Items, nil
		}
		if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) || strings.Contains(strings.ToLower(err.Error()), "the server doesn't have a resource type") {
			unsupportedCount++
			continue
		}
		return nil, fmt.Errorf("list %s.%s/%s: %w", gvr.Resource, gvr.Group, gvr.Version, err)
	}
	if unsupportedCount == len(gvrs) {
		return nil, nil
	}
	return nil, fmt.Errorf("no supported PolicyReport API found")
}

func extractPolicyResults(item unstructured.Unstructured) []domain.PolicyResult {
	resultsAny, _, _ := unstructured.NestedSlice(item.Object, "results")
	results := make([]domain.PolicyResult, 0, len(resultsAny))
	for _, r := range resultsAny {
		m, ok := r.(map[string]any)
		if !ok {
			continue
		}
		res := strings.ToLower(str(m["result"]))
		if res == "" {
			res = "pass"
		}
		results = append(results, domain.PolicyResult{
			Policy:   str(m["policy"]),
			Rule:     str(m["rule"]),
			Result:   res,
			Severity: strings.ToUpper(str(m["severity"])),
			Message:  str(m["message"]),
		})
	}
	return results
}
