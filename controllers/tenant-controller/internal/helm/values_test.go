package helm

import "testing"

func TestDefaultValuesTurnOnMetrics(t *testing.T) {
	values := DefaultValues("1", "2Gi")
	integrations, _ := values["integrations"].(map[string]interface{})
	metrics, _ := integrations["metricsServer"].(map[string]interface{})
	if metrics["enabled"] != true {
		t.Fatalf("without this, autoscaling can't read CPU or memory: %+v", values["integrations"])
	}
}

func networkPolicy(t *testing.T, values map[string]interface{}) map[string]interface{} {
	t.Helper()
	policies, _ := values["policies"].(map[string]interface{})
	np, _ := policies["networkPolicy"].(map[string]interface{})
	if np == nil {
		t.Fatalf("no networkPolicy in %+v", values["policies"])
	}
	return np
}

func TestDefaultValuesIsolateTenantNetworks(t *testing.T) {
	np := networkPolicy(t, DefaultValues("1", "2Gi"))
	if np["enabled"] != true {
		t.Fatal("network isolation must be on for every vCluster")
	}
	workload, _ := np["workload"].(map[string]interface{})
	ingress, _ := workload["ingress"].([]interface{})
	got := map[string]bool{}
	for _, rule := range ingress {
		from := rule.(map[string]interface{})["from"].([]interface{})[0].(map[string]interface{})
		ns := from["namespaceSelector"].(map[string]interface{})["matchLabels"].(map[string]interface{})["kubernetes.io/metadata.name"].(string)
		got[ns] = true
	}
	if len(got) != 2 || !got["ingress-nginx"] || !got["monitoring"] {
		t.Fatalf("only the ingress controller and monitoring may reach tenant pods, got %v", got)
	}
	egress, _ := workload["publicEgress"].(map[string]interface{})
	blocked := map[string]bool{}
	for _, cidr := range egress["except"].([]interface{}) {
		blocked[cidr.(string)] = true
	}
	for _, want := range []string{"169.254.0.0/16", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "127.0.0.0/8"} {
		if !blocked[want] {
			t.Errorf("tenant egress must not reach %s; blocked: %v", want, blocked)
		}
	}
	if egress["enabled"] != true || egress["cidr"] != "0.0.0.0/0" {
		t.Errorf("public internet egress should stay open, got %v", egress)
	}
}

func TestAllowedIngressNamespacesAreConfigurable(t *testing.T) {
	saved := AllowedIngressNamespaces
	defer func() { AllowedIngressNamespaces = saved }()
	AllowedIngressNamespaces = []string{"nginx-public"}
	workload := networkPolicy(t, DefaultValues("1", "2Gi"))["workload"].(map[string]interface{})
	if n := len(workload["ingress"].([]interface{})); n != 1 {
		t.Fatalf("want 1 ingress rule, got %d", n)
	}
}

func TestWithQuotaKeepsNetworkIsolation(t *testing.T) {
	values := WithQuota(DefaultValues("1", "2Gi"), "2", "4Gi")
	if networkPolicy(t, values)["enabled"] != true {
		t.Fatal("adding a quota must not drop the network policy")
	}
	policies := values["policies"].(map[string]interface{})
	if _, ok := policies["resourceQuota"]; !ok {
		t.Fatal("quota missing")
	}
	if _, ok := policies["limitRange"]; !ok {
		t.Fatal("limit range missing")
	}
}

// A nil ephemeral-storage renders as an empty value, which Kubernetes reads as
// a limit of 0 and evicts every pod that writes to disk. Every LimitRange
// value must be a real quantity.
func TestWithQuotaLimitRangeHasNoEmptyValues(t *testing.T) {
	values := WithQuota(DefaultValues("1", "2Gi"), "2", "4Gi")
	lr := values["policies"].(map[string]interface{})["limitRange"].(map[string]interface{})
	for _, section := range []string{"default", "defaultRequest"} {
		for k, v := range lr[section].(map[string]interface{}) {
			s, ok := v.(string)
			if !ok || s == "" {
				t.Errorf("limitRange.%s.%s = %#v, want a quantity", section, k, v)
			}
		}
	}
	if got := lr["default"].(map[string]interface{})["ephemeral-storage"]; got != EphemeralStorageLimit {
		t.Errorf("default ephemeral-storage = %v, want %s", got, EphemeralStorageLimit)
	}
}

// vCluster's metrics proxy dials the host metrics-server pod directly. The
// chart's control-plane policy doesn't allow that, so without this rule every
// HPA in a tenant vCluster fails with FailedGetResourceMetric (dev, m-payer).
func TestControlPlaneCanReachHostMetricsServer(t *testing.T) {
	np := networkPolicy(t, DefaultValues("1", "2Gi"))
	cp, _ := np["controlPlane"].(map[string]interface{})
	egress, _ := cp["egress"].([]interface{})
	if len(egress) != 1 {
		t.Fatalf("want one extra control-plane egress rule, got %v", cp)
	}
	rule := egress[0].(map[string]interface{})
	to := rule["to"].([]interface{})[0].(map[string]interface{})
	ns := to["namespaceSelector"].(map[string]interface{})["matchLabels"].(map[string]interface{})["kubernetes.io/metadata.name"]
	pod := to["podSelector"].(map[string]interface{})["matchLabels"].(map[string]interface{})["k8s-app"]
	if ns != "kube-system" || pod != "metrics-server" {
		t.Errorf("rule must target only the metrics-server pods in kube-system, got ns=%v pod=%v", ns, pod)
	}
	ports := rule["ports"].([]interface{})
	if len(ports) != 1 || ports[0].(map[string]interface{})["port"] != 10250 {
		t.Errorf("rule must open only the metrics-server container port 10250, got %v", ports)
	}
}

func TestControlPlaneEgressRendersWithQuota(t *testing.T) {
	values := WithQuota(DefaultValues("1", "2Gi"), "2", "4Gi")
	if _, ok := networkPolicy(t, values)["controlPlane"]; !ok {
		t.Fatal("adding a quota must not drop the control-plane egress rule")
	}
}

// The ingress controller runs on the host network, so its traffic comes from
// node addresses and only an ipBlock rule lets it in.
func TestNodeRangesMayReachTenantApps(t *testing.T) {
	saved := AllowedIngressCIDRs
	defer func() { AllowedIngressCIDRs = saved }()
	if Revision() != ValuesRevision {
		t.Fatal("without node ranges, existing vClusters must not be upgraded")
	}
	AllowedIngressCIDRs = []string{"10.2.11.0/24"}
	ingress := networkPolicy(t, DefaultValues("1", "2Gi"))["workload"].(map[string]interface{})["ingress"].([]interface{})
	last := ingress[len(ingress)-1].(map[string]interface{})["from"].([]interface{})[0].(map[string]interface{})
	block, _ := last["ipBlock"].(map[string]interface{})
	if len(ingress) != 3 || block["cidr"] != "10.2.11.0/24" {
		t.Fatalf("want the two namespaces and the node range, got %v", ingress)
	}
	if Revision() == ValuesRevision {
		t.Fatal("adding a node range must upgrade existing vClusters")
	}
}

func TestParseCIDRs(t *testing.T) {
	got, err := ParseCIDRs(" 10.2.11.0/24, 10.2.12.9/24 ,")
	if err != nil || len(got) != 2 || got[1] != "10.2.12.0/24" {
		t.Fatalf("got %v, %v", got, err)
	}
	if got, err := ParseCIDRs(""); err != nil || got != nil {
		t.Fatalf("empty: %v, %v", got, err)
	}
	for _, bad := range []string{"0.0.0.0/0", "::/0", "10.2.11.5", "nodes"} {
		if _, err := ParseCIDRs(bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}
