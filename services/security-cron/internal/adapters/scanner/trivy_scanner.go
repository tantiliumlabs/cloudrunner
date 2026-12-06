package scanner

import (
	"context"
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/core/domain"
)

type TrivyScanner struct {
	client dynamic.Interface
}

func NewTrivyScanner() (*TrivyScanner, error) {
	cfg, err := restConfigFromEnv()
	if err != nil {
		return nil, err
	}
	client, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("create dynamic client: %w", err)
	}
	return &TrivyScanner{client: client}, nil
}

// Scan reads Trivy Operator VulnerabilityReport CRDs (if installed) and converts them into
// the collector-compatible TrivyReport payloads.
func (s *TrivyScanner) Scan(ctx context.Context) ([]*domain.TrivyReport, error) {
	gvr := schema.GroupVersionResource{Group: "aquasecurity.github.io", Version: "v1alpha1", Resource: "vulnerabilityreports"}

	list, err := s.client.Resource(gvr).Namespace("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list trivy vulnerabilityreports: %w", err)
	}

	reports := make([]*domain.TrivyReport, 0, len(list.Items))
	for _, item := range list.Items {
		report := convertVulnerabilityReport(item)
		if report == nil {
			continue
		}
		reports = append(reports, report)
	}
	return reports, nil
}

func convertVulnerabilityReport(item unstructured.Unstructured) *domain.TrivyReport {
	ns := item.GetNamespace()

	// Trivy Operator stores data under .report (newer) or .status.report (older).
	reportObj, found, _ := unstructured.NestedMap(item.Object, "report")
	if !found {
		reportObj, _, _ = unstructured.NestedMap(item.Object, "status", "report")
	}
	if len(reportObj) == 0 {
		return nil
	}

	artifactName := extractArtifactName(reportObj)
	if strings.TrimSpace(artifactName) == "" {
		artifactName = item.GetName()
	}

	vulnsAny, _, _ := unstructured.NestedSlice(reportObj, "vulnerabilities")
	vulns := make([]domain.TrivyVulnerability, 0, len(vulnsAny))
	for _, v := range vulnsAny {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		vulns = append(vulns, domain.TrivyVulnerability{
			VulnerabilityID:  str(m["vulnerabilityID"], m["vulnerability_id"], m["id"]),
			Severity:         strings.ToUpper(str(m["severity"])),
			PkgName:          str(m["resource"], m["pkgName"], m["pkg_name"]),
			InstalledVersion: str(m["installedVersion"], m["installed_version"]),
			FixedVersion:     str(m["fixedVersion"], m["fixed_version"]),
		})
	}

	// trivy-operator stamps the scanned resource's identity onto the
	// VulnerabilityReport CR as labels -- the only per-workload-granular
	// signal available anywhere in this pipeline (namespace/image name
	// alone can't distinguish "which Deployment" when multiple workloads
	// share an image).
	labels := item.GetLabels()
	workload := labels["trivy-operator.resource.name"]
	workloadKind := labels["trivy-operator.resource.kind"]

	return &domain.TrivyReport{
		ArtifactName:    artifactName,
		Namespace:       ns,
		Workload:        workload,
		WorkloadKind:    workloadKind,
		Vulnerabilities: vulns,
	}
}

func extractArtifactName(reportObj map[string]any) string {
	artifact, _, _ := unstructured.NestedMap(reportObj, "artifact")
	if len(artifact) == 0 {
		artifact, _, _ = unstructured.NestedMap(reportObj, "artifact", "artifact")
	}

	repo := str(artifact["repository"], artifact["repo"], artifact["name"])
	tag := str(artifact["tag"])
	digest := str(artifact["digest"])

	if repo != "" && tag != "" {
		return fmt.Sprintf("%s:%s", repo, tag)
	}
	if repo != "" && digest != "" {
		return fmt.Sprintf("%s@%s", repo, digest)
	}
	if repo != "" {
		return repo
	}
	return ""
}

func str(values ...any) string {
	for _, v := range values {
		s, ok := v.(string)
		if ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}
