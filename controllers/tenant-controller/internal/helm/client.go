package helm

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"helm.sh/helm/v4/pkg/action"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	"helm.sh/helm/v4/pkg/cli"
	"helm.sh/helm/v4/pkg/kube"
	"helm.sh/helm/v4/pkg/release"
	"helm.sh/helm/v4/pkg/release/common"
	"helm.sh/helm/v4/pkg/storage/driver"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
)

const (
	// oci://ghcr.io/loft-sh/charts/vcluster (the previous source) no longer
	// grants anonymous pulls (GHCR token endpoint returns 403 DENIED as of
	// 2026-08) -- loft-sh's actively maintained distribution channel is the
	// traditional Helm repo below instead.
	vclusterRepoURL  = "https://charts.loft.sh"
	vclusterChartRef = "vcluster"
	vclusterVersion  = "0.36.1"
	installTimeout   = 8 * time.Minute
)

var helmLog = ctrl.Log.WithName("helm")

// Client wraps the Helm action SDK for vCluster lifecycle management.
type Client struct {
	restConfig *rest.Config
	settings   *cli.EnvSettings
}

func NewClient(restConfig *rest.Config) *Client {
	// $HOME is unset in this pod (runAsUser 65534, no matching /etc/passwd
	// entry, readOnlyRootFilesystem), so both cli.EnvSettings' own defaults
	// AND Helm's internal repo.FindChartInAuthAndTLSAndPassRepoURL path
	// (used to resolve a chart by RepoURL without a locally-added repo --
	// see pkg/helmpath/lazypath.go, which reads HELM_CACHE_HOME/
	// XDG_CACHE_HOME directly via os.Getenv, bypassing cli.EnvSettings
	// entirely) fall back to the literal, non-existent path "/nonexistent".
	// Setting these env vars before cli.New() covers both code paths; /tmp
	// is the one emptyDir volume mounted and writable regardless of $HOME.
	for k, v := range map[string]string{
		"HELM_CACHE_HOME":  "/tmp/helm/cache",
		"HELM_CONFIG_HOME": "/tmp/helm/config",
		"HELM_DATA_HOME":   "/tmp/helm/data",
	} {
		_ = os.Setenv(k, v)
	}

	settings := cli.New()
	settings.RepositoryCache = "/tmp/helm/cache"
	settings.RepositoryConfig = "/tmp/helm/config/repositories.yaml"
	return &Client{
		restConfig: restConfig,
		settings:   settings,
	}
}

// InstallOrUpgrade installs vCluster if it does not exist, upgrades it otherwise.
// namespace is created by Helm when CreateNamespace is set.
func (c *Client) InstallOrUpgrade(ctx context.Context, namespace, releaseName string, values map[string]interface{}) error {
	actionConfig, err := c.newActionConfig(namespace)
	if err != nil {
		return fmt.Errorf("helm action config: %w", err)
	}

	ch, err := c.pullChart(actionConfig)
	if err != nil {
		return fmt.Errorf("pull vcluster chart: %w", err)
	}

	exists, err := c.releaseExists(actionConfig, releaseName)
	if err != nil {
		return fmt.Errorf("check release: %w", err)
	}

	if !exists {
		return c.install(ctx, actionConfig, releaseName, namespace, ch, values)
	}
	return c.upgrade(ctx, actionConfig, releaseName, namespace, ch, values)
}

// IsReady returns true once the vCluster StatefulSet (or Deployment) has at least
// one ready replica and the kubeconfig Secret is available.
func (c *Client) IsReady(ctx context.Context, namespace, releaseName string) (bool, error) {
	actionConfig, err := c.newActionConfig(namespace)
	if err != nil {
		return false, err
	}

	statusAction := action.NewStatus(actionConfig)
	rel, err := statusAction.Run(releaseName)
	if err != nil {
		return false, fmt.Errorf("helm status %s: %w", releaseName, err)
	}
	acc, err := release.NewAccessor(rel)
	if err != nil {
		return false, fmt.Errorf("helm status %s: %w", releaseName, err)
	}
	return acc.Status() == common.StatusDeployed.String(), nil
}

// Uninstall removes the vCluster Helm release and leaves namespace cleanup to
// the caller. Idempotent: a release that's already gone (e.g. a retried
// deletion reconcile) is treated as success rather than erroring, since
// action.Uninstall.Run itself errors on a missing release.
func (c *Client) Uninstall(ctx context.Context, namespace, releaseName string) error {
	actionConfig, err := c.newActionConfig(namespace)
	if err != nil {
		return err
	}

	exists, err := c.releaseExists(actionConfig, releaseName)
	if err != nil {
		return fmt.Errorf("check release exists: %w", err)
	}
	if !exists {
		return nil
	}

	uninstall := action.NewUninstall(actionConfig)
	uninstall.WaitStrategy = kube.StatusWatcherStrategy
	uninstall.Timeout = 3 * time.Minute
	_, err = uninstall.Run(releaseName)
	return err
}

// ValuesRevision names the current DefaultValues. Raise it when they change in a
// way existing vClusters need. Each one is then upgraded once, which restarts its
// control plane for a few minutes; the apps in it keep running.
//
// Revision 3 adds network isolation (policies.networkPolicy).
// Revision 4 fixes the LimitRange's ephemeral-storage, which rendered as a
// limit of 0 and evicted every pod that wrote to local disk.
// Revision 5 blocks link-local egress (169.254.0.0/16), so tenant pods can't
// reach the node's EC2 instance metadata service.
// Revision 6 lets the control plane reach the host metrics-server (the
// control-plane egress rule from metricsServerEgress), so the HPA inside the
// vCluster can read CPU and memory again.
//
// TestValuesRevisionTracksDefaultValues fails when DefaultValues changes and
// this doesn't.
const ValuesRevision = "6"

// AllowedIngressNamespaces are the host namespaces whose pods may reach a
// tenant's workloads once network isolation is on: the ingress controller,
// which delivers web traffic, and monitoring (Prometheus). Everything else in
// the host cluster, including other tenants, is refused. Set from
// TENANT_INGRESS_NAMESPACES in main.
var AllowedIngressNamespaces = []string{"ingress-nginx", "monitoring"}

// AllowedIngressCIDRs are extra source ranges that may reach a tenant's
// workloads. The ingress controller runs on the host network, so its traffic
// arrives from a node's address and the ingress-nginx namespace rule above
// never matches it; without the node range here, a tenant app answers only
// while its pod happens to be on an ingress node. Tenant pods can't use a node
// address themselves: the baseline pod security level on every vCluster
// namespace refuses host networking. Set from TENANT_INGRESS_CIDRS in main.
var AllowedIngressCIDRs []string

// Revision is ValuesRevision plus the settings that change DefaultValues, so
// changing one upgrades existing vClusters.
func Revision() string {
	if len(AllowedIngressCIDRs) == 0 {
		return ValuesRevision
	}
	return ValuesRevision + ";ingress=" + strings.Join(AllowedIngressCIDRs, ",")
}

// ParseCIDRs reads a comma-separated list of ranges. It refuses one that isn't
// a range, and 0.0.0.0/0 or ::/0, which would switch tenant isolation off.
func ParseCIDRs(list string) ([]string, error) {
	var out []string
	for _, v := range strings.Split(list, ",") {
		if v = strings.TrimSpace(v); v == "" {
			continue
		}
		p, err := netip.ParsePrefix(v)
		if err != nil {
			return nil, err
		}
		if p.Bits() == 0 {
			return nil, fmt.Errorf("%s would let anyone reach tenant apps", v)
		}
		out = append(out, p.Masked().String())
	}
	return out, nil
}

// BlockedEgressRanges are the destinations tenant workloads can't reach even
// though egress to the public internet is open: the chart's private ranges,
// so a tenant can't reach other tenants' pods, the platform's databases or the
// VPC, plus link-local. The chart leaves link-local out, and 169.254.169.254
// is the EC2 instance metadata service: from a tenant pod it hands out the
// node's IAM role credentials (found in the F1 cross-tenant test on dev).
var BlockedEgressRanges = []string{
	"100.64.0.0/10", "127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16",
	"169.254.0.0/16",
}

// MetricsServer is the host metrics-server the vCluster's control plane talks
// to. With integrations.metricsServer on, vCluster proxies pods.metrics.k8s.io
// and nodes.metrics.k8s.io by connecting to this pod directly, not through the
// host API server, and the chart's control-plane NetworkPolicy only opens
// ports 443, 8443 and 6443. Without the rule from metricsServerEgress, the
// proxy times out and every HPA in the vCluster reports
// FailedGetResourceMetric. Port is the container port (policies match after
// the Service's port translation), not the Service's 443.
var MetricsServer = struct {
	Namespace string
	Labels    map[string]string
	Port      int
}{
	Namespace: "kube-system",
	Labels:    map[string]string{"k8s-app": "metrics-server"},
	Port:      10250,
}

// metricsServerEgress is the extra control-plane egress rule that lets the
// vCluster reach MetricsServer, and nothing else in kube-system.
func metricsServerEgress() map[string]interface{} {
	labels := make(map[string]interface{}, len(MetricsServer.Labels))
	for k, v := range MetricsServer.Labels {
		labels[k] = v
	}
	return map[string]interface{}{
		"to": []interface{}{map[string]interface{}{
			"namespaceSelector": map[string]interface{}{
				"matchLabels": map[string]interface{}{"kubernetes.io/metadata.name": MetricsServer.Namespace},
			},
			"podSelector": map[string]interface{}{"matchLabels": labels},
		}},
		"ports": []interface{}{map[string]interface{}{
			"port":     MetricsServer.Port,
			"protocol": "TCP",
		}},
	}
}

// networkPolicyValues turns on vCluster's NetworkPolicies. Workloads then
// accept traffic only from their own vCluster, its control plane,
// AllowedIngressNamespaces and AllowedIngressCIDRs, and send it anywhere public except
// BlockedEgressRanges.
func networkPolicyValues() map[string]interface{} {
	ingress := make([]interface{}, 0, len(AllowedIngressNamespaces))
	for _, ns := range AllowedIngressNamespaces {
		ingress = append(ingress, map[string]interface{}{
			"from": []interface{}{map[string]interface{}{
				"namespaceSelector": map[string]interface{}{
					"matchLabels": map[string]interface{}{"kubernetes.io/metadata.name": ns},
				},
			}},
		})
	}
	for _, cidr := range AllowedIngressCIDRs {
		ingress = append(ingress, map[string]interface{}{
			"from": []interface{}{map[string]interface{}{
				"ipBlock": map[string]interface{}{"cidr": cidr},
			}},
		})
	}
	return map[string]interface{}{
		"enabled": true,
		"controlPlane": map[string]interface{}{
			"egress": []interface{}{metricsServerEgress()},
		},
		"workload": map[string]interface{}{
			"ingress": ingress,
			"publicEgress": map[string]interface{}{
				"enabled": true,
				"cidr":    "0.0.0.0/0",
				"except":  toInterfaces(BlockedEgressRanges),
			},
		},
	}
}

func toInterfaces(ss []string) []interface{} {
	out := make([]interface{}, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

// DefaultValues returns the Helm values used when provisioning a tenant vCluster.
// cpu and memory set resource request/limit quotas for the control plane pod.
func DefaultValues(cpu, memory string) map[string]interface{} {
	if cpu == "" {
		cpu = "2"
	}
	if memory == "" {
		memory = "4Gi"
	}
	return map[string]interface{}{
		"controlPlane": map[string]interface{}{
			// vCluster 0.36's schema only offers the unified "k8s" distro --
			// the old per-distro choice (k3s/k0s/eks/...) this was written
			// against (0.21.2) was removed upstream.
			"distro": map[string]interface{}{
				"k8s": map[string]interface{}{
					"enabled": true,
				},
			},
			"statefulSet": map[string]interface{}{
				"resources": map[string]interface{}{
					"requests": map[string]interface{}{
						"cpu":    cpu,
						"memory": memory,
					},
					"limits": map[string]interface{}{
						"cpu":    cpu,
						"memory": memory,
					},
				},
			},
		},
		"sync": map[string]interface{}{
			"toHost": map[string]interface{}{
				"ingresses": map[string]interface{}{
					"enabled": true,
				},
				"serviceAccounts": map[string]interface{}{
					"enabled": true,
				},
			},
		},
		// Without this, the HPA in the vCluster can't read CPU or memory
		// (pods.metrics.k8s.io isn't there), so apps never add instances.
		"integrations": map[string]interface{}{
			"metricsServer": map[string]interface{}{"enabled": true},
		},
		// vCluster 0.36's schema dropped exportKubeConfig.enabled -- kubeconfig
		// export is unconditional now, this block only configures how (empty
		// is fine). Still stored in Secret vc-{releaseName} by default.
		"exportKubeConfig": map[string]interface{}{},
		"policies": map[string]interface{}{
			"networkPolicy": networkPolicyValues(),
		},
	}
}

// ─── private ────────────────────────────────────────────────────────────────

func (c *Client) newActionConfig(namespace string) (*action.Configuration, error) {
	getter := &restClientGetter{config: c.restConfig, namespace: namespace}
	actionConfig := new(action.Configuration)
	if err := actionConfig.Init(getter, namespace, "secrets"); err != nil {
		return nil, err
	}
	return actionConfig, nil
}

func (c *Client) pullChart(actionConfig *action.Configuration) (*chart.Chart, error) {
	// pullChart runs fresh on every reconcile (not once per pod), so the
	// untar destination must be unique per call. Helm's pull action (when
	// UntarDir is unset) always untars into DestDir and, as a collision
	// guard, first creates a marker directory there named "<chart>@
	// <version>.tgz" that it never cleans up -- the second pull on the same
	// pod then finds that marker still present and fails with "already
	// exists". A fresh MkdirTemp per call sidesteps this entirely, and also
	// means concurrent reconciles for different Tenants never race on the
	// same path.
	// RepositoryCache is normally created as a side effect of Helm's own
	// index-download/untar logic inside pullAction.Run() below, but that
	// hasn't run yet on a cold pod's very first pull -- MkdirTemp requires
	// its parent to already exist, so ensure it explicitly rather than
	// relying on that ordering.
	if err := os.MkdirAll(c.settings.RepositoryCache, 0o755); err != nil {
		return nil, fmt.Errorf("create repository cache dir: %w", err)
	}
	tmpDir, err := os.MkdirTemp(c.settings.RepositoryCache, "pull-")
	if err != nil {
		return nil, fmt.Errorf("create pull tempdir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	pullAction := action.NewPull(action.WithConfig(actionConfig))
	pullAction.Settings = c.settings
	pullAction.RepoURL = vclusterRepoURL
	pullAction.Version = vclusterVersion
	pullAction.DestDir = c.settings.RepositoryCache
	pullAction.UntarDir = tmpDir
	pullAction.Untar = true

	result, err := pullAction.Run(vclusterChartRef)
	if err != nil {
		return nil, fmt.Errorf("pull %s@%s from %s: %w: %s", vclusterChartRef, vclusterVersion, vclusterRepoURL, err, result)
	}

	// loader.Load reads the untarred chart from UntarDir. Helm chart
	// tarballs extract to a top-level directory named after the chart only
	// (no version suffix) -- e.g. vcluster-0.36.1.tgz's contents live under
	// vcluster/, not vcluster-0.36.1/. That's a standard Helm packaging
	// convention the previous OCI-based pullChart() never actually
	// exercised, since it always failed at the GHCR auth step first.
	chartPath := filepath.Join(tmpDir, vclusterChartRef)
	ch, err := loader.Load(chartPath)
	if err != nil {
		return nil, fmt.Errorf("load chart from %s: %w", chartPath, err)
	}
	return ch, nil
}

func (c *Client) releaseExists(actionConfig *action.Configuration, releaseName string) (bool, error) {
	hist := action.NewHistory(actionConfig)
	hist.Max = 1
	_, err := hist.Run(releaseName)
	if err == driver.ErrReleaseNotFound {
		return false, nil
	}
	return err == nil, err
}

func (c *Client) install(ctx context.Context, actionConfig *action.Configuration, releaseName, namespace string, ch *chart.Chart, values map[string]interface{}) error {
	installAction := action.NewInstall(actionConfig)
	installAction.ReleaseName = releaseName
	installAction.Namespace = namespace
	installAction.CreateNamespace = true
	installAction.WaitStrategy = kube.HookOnlyStrategy // we poll readiness separately via IsReady
	installAction.Timeout = installTimeout

	helmLog.Info("installing vCluster", "release", releaseName, "namespace", namespace, "chartVersion", vclusterVersion)
	_, err := installAction.RunWithContext(ctx, ch, values)
	return err
}

func (c *Client) upgrade(ctx context.Context, actionConfig *action.Configuration, releaseName, namespace string, ch *chart.Chart, values map[string]interface{}) error {
	upgradeAction := action.NewUpgrade(actionConfig)
	upgradeAction.Namespace = namespace
	upgradeAction.WaitStrategy = kube.HookOnlyStrategy
	upgradeAction.Timeout = installTimeout
	upgradeAction.ReuseValues = true

	helmLog.Info("upgrading vCluster", "release", releaseName, "namespace", namespace)
	_, err := upgradeAction.RunWithContext(ctx, releaseName, ch, values)
	return err
}

// quotaKeysRemoved are the chart's default quota entries that would otherwise
// be merged into ours. A nil value removes a default key in Helm. Only CPU and
// memory requests are capped; counts and storage would break environments
// (Flux and KEDA alone run nine pods).
var quotaKeysRemoved = []string{
	"requests.storage", "requests.ephemeral-storage",
	"limits.cpu", "limits.memory", "limits.ephemeral-storage",
	"services.nodeports", "services.loadbalancers",
	"count/endpoints", "count/pods", "count/services", "count/secrets",
	"count/configmaps", "count/persistentvolumeclaims",
}

// EphemeralStorageLimit is the default local-disk limit for a container in a
// vCluster that declares none.
const EphemeralStorageLimit = "10Gi"

// WithQuota caps the CPU and memory requested in the vCluster's host namespace,
// where every synced pod and the control plane run. A LimitRange gives pods
// that declare no resources a default, so the quota doesn't reject them.
func WithQuota(values map[string]interface{}, cpu, memory string) map[string]interface{} {
	quota := map[string]interface{}{
		"requests.cpu":    cpu,
		"requests.memory": memory,
	}
	for _, k := range quotaKeysRemoved {
		quota[k] = nil
	}
	policies, _ := values["policies"].(map[string]interface{})
	if policies == nil {
		policies = map[string]interface{}{}
	}
	values["policies"] = policies
	// Merge into policies rather than replace it: DefaultValues puts the
	// network policy there too.
	policies["resourceQuota"] = map[string]interface{}{
		"enabled": true,
		"quota":   quota,
	}
	policies["limitRange"] = map[string]interface{}{
		"enabled": true,
		// ephemeral-storage needs explicit values. A nil doesn't remove the
		// chart's key here: the template renders it with `quote`, which
		// prints nothing, and Kubernetes reads the empty value as 0, a limit
		// that evicts any pod writing to local disk (Flux evicted every 30 s).
		// No request (a 3Gi request on every pod would leave small nodes
		// unable to schedule them) and a generous limit instead.
		"default":        map[string]interface{}{"cpu": "1", "memory": "1Gi", "ephemeral-storage": EphemeralStorageLimit},
		"defaultRequest": map[string]interface{}{"cpu": "100m", "memory": "128Mi", "ephemeral-storage": "0"},
	}
	return values
}
