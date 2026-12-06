package scanner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/core/ports"
)

var sbomReportGVR = schema.GroupVersionResource{Group: "aquasecurity.github.io", Version: "v1alpha1", Resource: "sbomreports"}

type SupplyChainScanner struct {
	dynamicClient  dynamic.Interface
	k8sClient      ports.KubernetesClient
	publicKeyPath  string
	certIdentity   string
	certOIDCIssuer string
}

// NewSupplyChainScanner reads its signature-verification policy from env
// vars: COSIGN_PUBLIC_KEY for key-based verification, or
// COSIGN_CERT_IDENTITY + COSIGN_CERT_OIDC_ISSUER for Sigstore keyless
// verification (e.g. GitHub Actions OIDC). Neither set means signature
// checking is skipped entirely (see SupplyChainReport.SigningCheckConfigured) --
// SBOM coverage is unaffected either way.
func NewSupplyChainScanner(k8sClient ports.KubernetesClient) (*SupplyChainScanner, error) {
	cfg, err := restConfigFromEnv()
	if err != nil {
		return nil, err
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("create dynamic client: %w", err)
	}
	return &SupplyChainScanner{
		dynamicClient:  dyn,
		k8sClient:      k8sClient,
		publicKeyPath:  os.Getenv("COSIGN_PUBLIC_KEY"),
		certIdentity:   os.Getenv("COSIGN_CERT_IDENTITY"),
		certOIDCIssuer: os.Getenv("COSIGN_CERT_OIDC_ISSUER"),
	}, nil
}

func (s *SupplyChainScanner) Scan(ctx context.Context) (*domain.SupplyChainReport, error) {
	images, err := s.distinctRunningImages(ctx)
	if err != nil {
		return nil, fmt.Errorf("enumerate running images: %w", err)
	}

	imagesWithSBOM, err := s.imagesWithSBOM(ctx)
	if err != nil {
		return nil, fmt.Errorf("list sbom reports: %w", err)
	}

	report := &domain.SupplyChainReport{
		Timestamp:   time.Now().UTC(),
		TotalImages: len(images),
	}

	var withoutSBOM []string
	for img := range images {
		if _, ok := imagesWithSBOM[img]; !ok {
			withoutSBOM = append(withoutSBOM, img)
		}
	}
	sort.Strings(withoutSBOM)
	report.ImagesWithoutSBOM = withoutSBOM
	if len(images) > 0 {
		report.SBOMCoveragePercent = float64(len(images)-len(withoutSBOM)) / float64(len(images)) * 100
	}

	report.SigningCheckConfigured = s.publicKeyPath != "" || (s.certIdentity != "" && s.certOIDCIssuer != "")
	if report.SigningCheckConfigured {
		var unsigned []string
		signedCount := 0
		for img := range images {
			if s.verifyImageSignature(ctx, img) {
				signedCount++
			} else {
				unsigned = append(unsigned, img)
			}
		}
		sort.Strings(unsigned)
		report.UnsignedImages = unsigned
		if len(images) > 0 {
			report.SignedImagesPercent = float64(signedCount) / float64(len(images)) * 100
		}
	}

	return report, nil
}

func (s *SupplyChainScanner) distinctRunningImages(ctx context.Context) (map[string]struct{}, error) {
	namespaces, err := s.k8sClient.GetNamespaces(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get namespaces: %w", err)
	}

	images := make(map[string]struct{})
	for _, ns := range namespaces.Items {
		pods, err := s.k8sClient.GetPods(ctx, ns.Name)
		if err != nil {
			continue
		}
		for _, pod := range pods.Items {
			for _, c := range pod.Spec.Containers {
				if c.Image != "" {
					images[c.Image] = struct{}{}
				}
			}
			for _, c := range pod.Spec.InitContainers {
				if c.Image != "" {
					images[c.Image] = struct{}{}
				}
			}
		}
	}
	return images, nil
}

// imagesWithSBOM reads SBOMReport CRDs (same trivy-operator plugin
// architecture as VulnerabilityReport, confirmed live: identical
// artifact.{repository,tag,digest} shape) and returns the set of image
// references that have one.
func (s *SupplyChainScanner) imagesWithSBOM(ctx context.Context) (map[string]struct{}, error) {
	list, err := s.dynamicClient.Resource(sbomReportGVR).Namespace("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list sbomreports: %w", err)
	}

	images := make(map[string]struct{}, len(list.Items))
	for _, item := range list.Items {
		reportObj, found, _ := unstructured.NestedMap(item.Object, "report")
		if !found {
			reportObj, _, _ = unstructured.NestedMap(item.Object, "status", "report")
		}
		if len(reportObj) == 0 {
			continue
		}
		name := extractArtifactName(reportObj)
		if name != "" {
			images[name] = struct{}{}
		}
	}
	return images, nil
}

func (s *SupplyChainScanner) verifyImageSignature(ctx context.Context, image string) bool {
	args := []string{"verify", image}
	switch {
	case s.publicKeyPath != "":
		args = append(args, "--key", s.publicKeyPath)
	case s.certIdentity != "" && s.certOIDCIssuer != "":
		args = append(args, "--certificate-identity", s.certIdentity, "--certificate-oidc-issuer", s.certOIDCIssuer)
	default:
		return false // Scan() only calls this when SigningCheckConfigured is true
	}

	cmd := exec.CommandContext(ctx, "cosign", args...)
	// cosign verify's exit code IS the signal: 0 means a valid signature
	// was found and verified against the configured policy, non-zero means
	// unsigned/invalid/policy-mismatch. Its stdout/stderr are diagnostic
	// noise for this purpose, not something to parse.
	return cmd.Run() == nil
}
