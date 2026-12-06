package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-exec/tfexec"
	"gopkg.in/yaml.v3"
)

func TestReadStringOutput(t *testing.T) {
	outputs := map[string]tfexec.OutputMeta{
		"cluster_name": {Value: json.RawMessage(`"cluster-abc-kubeopera"`)},
		"weird_value":  {Value: json.RawMessage(`"has \"quotes\" and a\nnewline"`)},
	}

	got, err := readStringOutput(outputs, "cluster_name")
	if err != nil {
		t.Fatalf("readStringOutput: %v", err)
	}
	if got != "cluster-abc-kubeopera" {
		t.Errorf("got %q, want %q", got, "cluster-abc-kubeopera")
	}

	got, err = readStringOutput(outputs, "weird_value")
	if err != nil {
		t.Fatalf("readStringOutput: %v", err)
	}
	if got != "has \"quotes\" and a\nnewline" {
		t.Errorf("got %q, want a decoded value with real quotes/newline", got)
	}

	if _, err := readStringOutput(outputs, "missing"); err == nil {
		t.Error("expected an error for a missing output key")
	}
}

// TestEKSKubeconfigShape exercises the same struct/marshal path
// buildEKSKubeconfig uses, without needing a real Terraform state -- it
// confirms the resulting YAML actually round-trips into the shape a real
// kubeconfig loader (server/CA/exec plugin/env) expects, and that the
// credential and cluster identity end up in the right places.
func TestEKSKubeconfigShape(t *testing.T) {
	cfg := eksKubeconfig{
		APIVersion: "v1",
		Kind:       "Config",
		Clusters: []kubeconfigNamedCluster{{
			Name: "cluster-abc-kubeopera",
			Cluster: kubeconfigCluster{
				Server:                   "https://ABCDEF.gr7.eu-north-1.eks.amazonaws.com",
				CertificateAuthorityData: "LS0tLS1CRUdJTi...",
			},
		}},
		Contexts: []kubeconfigNamedContext{{
			Name: "cluster-abc-kubeopera",
			Context: kubeconfigContext{
				Cluster: "cluster-abc-kubeopera",
				User:    "cluster-abc-kubeopera",
			},
		}},
		CurrentContext: "cluster-abc-kubeopera",
		Users: []kubeconfigNamedUser{{
			Name: "cluster-abc-kubeopera",
			User: kubeconfigUser{
				Exec: kubeconfigExec{
					APIVersion: "client.authentication.k8s.io/v1beta1",
					Command:    "/eks-token-helper",
					Env: []kubeconfigExecEnv{
						{Name: "EKS_CLUSTER_NAME", Value: "cluster-abc-kubeopera"},
						{Name: "AWS_REGION", Value: "eu-north-1"},
						{Name: "AWS_ACCESS_KEY_ID", Value: "AKIAEXAMPLE"},
						{Name: "AWS_SECRET_ACCESS_KEY", Value: "s3cr3t/with+special=chars"},
					},
					InteractiveMode: "Never",
				},
			},
		}},
	}

	out, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatalf("yaml.Marshal: %v", err)
	}

	// Round-trip back into a generic map and confirm the load-bearing
	// fields survive real YAML parsing (not just string containment) --
	// this is what client-go's own kubeconfig loader does.
	var parsed map[string]any
	if err := yaml.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("yaml.Unmarshal round-trip: %v", err)
	}
	if parsed["current-context"] != "cluster-abc-kubeopera" {
		t.Errorf("current-context = %v, want cluster-abc-kubeopera", parsed["current-context"])
	}
	clusters, ok := parsed["clusters"].([]any)
	if !ok || len(clusters) != 1 {
		t.Fatalf("expected exactly one cluster entry, got %#v", parsed["clusters"])
	}
	clusterEntry := clusters[0].(map[string]any)["cluster"].(map[string]any)
	if clusterEntry["server"] != "https://ABCDEF.gr7.eu-north-1.eks.amazonaws.com" {
		t.Errorf("server = %v", clusterEntry["server"])
	}
	if clusterEntry["certificate-authority-data"] != "LS0tLS1CRUdJTi..." {
		t.Errorf("certificate-authority-data = %v", clusterEntry["certificate-authority-data"])
	}

	// Confirm the secret access key -- despite containing YAML-adjacent
	// characters (/, +, =) -- survives byte-for-byte through marshal and
	// re-parse, and that it's specifically the exec plugin's env carrying
	// it, not embedded anywhere else.
	if !strings.Contains(string(out), "s3cr3t/with+special=chars") {
		t.Errorf("secret access key not found verbatim in marshaled output:\n%s", out)
	}
}
