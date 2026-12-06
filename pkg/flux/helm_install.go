package flux

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"helm.sh/helm/v4/pkg/action"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	"helm.sh/helm/v4/pkg/cli"
	"helm.sh/helm/v4/pkg/kube"
	"helm.sh/helm/v4/pkg/storage/driver"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// chartRepoURL/chartRef/chartVersion pin the exact Flux install this package
// produces -- flux2 2.19.0 (app version 2.9.1), the newest stable release as
// of this writing, and a strict superset of the previous embedded
// install-v2.9.4.yaml's own controller bundle (confirmed by rendering the
// chart: it deploys source-controller, kustomize-controller, helm-controller,
// notification-controller, and the image-{reflector,automation}-controller
// pair, all in flux-system, matching controllersToCheck below unchanged).
const (
	chartRepoURL    = "https://fluxcd-community.github.io/helm-charts"
	chartRef        = "flux2"
	chartVersion    = "2.19.0"
	helmReleaseName = "flux"
	installTimeout  = 5 * time.Minute
)

// InstallFluxViaHelm installs (or upgrades) Flux's core controllers into the
// cluster described by restConfig using Flux's own official Helm chart,
// rather than a hand-maintained embedded manifest -- this is what actually
// makes Flux's own installation a Helm-driven, repeatable step rather than a
// one-off raw-manifest apply. Idempotent: safe to call on every reconcile
// while waiting for the install to converge, mirroring ApplyCore's previous
// contract exactly (same signature, same "call it repeatedly until
// IsHealthy" usage at both existing call sites).
//
// fieldManager is accepted for signature compatibility with the previous
// server-side-apply-based ApplyCore but is unused here -- Helm's own release
// storage mechanism (a Secret per revision, tracked by helmReleaseName)
// already provides the equivalent "who owns this" bookkeeping, and passing
// it through to Helm's action config would only relabel its own internal log
// lines, not change ownership semantics.
func InstallFluxViaHelm(ctx context.Context, restConfig *rest.Config, fieldManager string) error {
	settings := newHelmSettings()

	actionConfig, err := newHelmActionConfig(restConfig, settings, Namespace)
	if err != nil {
		return fmt.Errorf("helm action config: %w", err)
	}

	ch, err := pullFluxChart(settings, actionConfig)
	if err != nil {
		return fmt.Errorf("pull flux2 chart: %w", err)
	}

	fluxLog.Info("installing flux via helm", "chart", chartRef, "chartVersion", chartVersion, "release", helmReleaseName, "fieldManager", fieldManager)

	exists, err := fluxReleaseExists(actionConfig)
	if err != nil {
		return fmt.Errorf("check flux release: %w", err)
	}
	if !exists {
		return installFluxRelease(ctx, actionConfig, ch)
	}
	return upgradeFluxRelease(ctx, actionConfig, ch)
}

// ─── private ────────────────────────────────────────────────────────────────

// newHelmSettings mirrors tenant-controller/internal/helm.NewClient's own
// workaround verbatim: $HOME is unset in a distroless/restricted pod
// (runAsUser 65534, no matching /etc/passwd entry, readOnlyRootFilesystem),
// so both cli.EnvSettings' defaults AND Helm's internal chart-by-RepoURL
// resolution path (pkg/helmpath/lazypath.go, which reads HELM_CACHE_HOME/
// XDG_CACHE_HOME directly via os.Getenv, bypassing cli.EnvSettings entirely)
// fall back to the literal, non-existent path "/nonexistent" otherwise.
func newHelmSettings() *cli.EnvSettings {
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
	return settings
}

func newHelmActionConfig(restConfig *rest.Config, settings *cli.EnvSettings, namespace string) (*action.Configuration, error) {
	getter := &fluxRestClientGetter{config: restConfig, namespace: namespace}
	actionConfig := new(action.Configuration)
	if err := actionConfig.Init(getter, namespace, "secrets"); err != nil {
		return nil, err
	}
	return actionConfig, nil
}

func pullFluxChart(settings *cli.EnvSettings, actionConfig *action.Configuration) (*chart.Chart, error) {
	// Same fresh-tempdir-per-call reasoning as tenant-controller's pullChart:
	// Helm's pull action (UntarDir unset) always untars into DestDir and
	// first creates a marker directory there named "<chart>@<version>.tgz"
	// that it never cleans up, so a second pull on the same pod would
	// otherwise fail with "already exists". A fresh MkdirTemp per call
	// sidesteps this and avoids concurrent-reconcile races.
	if err := os.MkdirAll(settings.RepositoryCache, 0o755); err != nil {
		return nil, fmt.Errorf("create repository cache dir: %w", err)
	}
	tmpDir, err := os.MkdirTemp(settings.RepositoryCache, "pull-")
	if err != nil {
		return nil, fmt.Errorf("create pull tempdir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	pullAction := action.NewPull(action.WithConfig(actionConfig))
	pullAction.Settings = settings
	pullAction.RepoURL = chartRepoURL
	pullAction.Version = chartVersion
	pullAction.DestDir = settings.RepositoryCache
	pullAction.UntarDir = tmpDir
	pullAction.Untar = true

	result, err := pullAction.Run(chartRef)
	if err != nil {
		return nil, fmt.Errorf("pull %s@%s from %s: %w: %s", chartRef, chartVersion, chartRepoURL, err, result)
	}

	chartPath := filepath.Join(tmpDir, chartRef)
	ch, err := loader.Load(chartPath)
	if err != nil {
		return nil, fmt.Errorf("load chart from %s: %w", chartPath, err)
	}
	return ch, nil
}

func fluxReleaseExists(actionConfig *action.Configuration) (bool, error) {
	hist := action.NewHistory(actionConfig)
	hist.Max = 1
	_, err := hist.Run(helmReleaseName)
	if err == driver.ErrReleaseNotFound {
		return false, nil
	}
	return err == nil, err
}

func installFluxRelease(ctx context.Context, actionConfig *action.Configuration, ch *chart.Chart) error {
	installAction := action.NewInstall(actionConfig)
	installAction.ReleaseName = helmReleaseName
	installAction.Namespace = Namespace
	installAction.CreateNamespace = true
	installAction.WaitStrategy = kube.HookOnlyStrategy // caller polls convergence separately via IsHealthy
	installAction.Timeout = installTimeout

	_, err := installAction.RunWithContext(ctx, ch, nil)
	return err
}

func upgradeFluxRelease(ctx context.Context, actionConfig *action.Configuration, ch *chart.Chart) error {
	upgradeAction := action.NewUpgrade(actionConfig)
	upgradeAction.Namespace = Namespace
	upgradeAction.WaitStrategy = kube.HookOnlyStrategy
	upgradeAction.Timeout = installTimeout
	upgradeAction.ReuseValues = true

	_, err := upgradeAction.RunWithContext(ctx, helmReleaseName, ch, nil)
	return err
}

// fluxRestClientGetter implements genericclioptions.RESTClientGetter using an
// arbitrary *rest.Config (the target cluster's, not this pod's own in-cluster
// config) so Helm SDK actions work against a cluster this controller only
// holds a rest.Config for. Deliberately a separate, unexported type from
// tenant-controller's own restClientGetter (identical in every field and
// method) rather than a cross-package import -- pkg/flux is a synced-source
// package, not a real Go module dependency (see this package's doc comment).
type fluxRestClientGetter struct {
	config    *rest.Config
	namespace string
}

func (r *fluxRestClientGetter) ToRESTConfig() (*rest.Config, error) {
	return r.config, nil
}

func (r *fluxRestClientGetter) ToDiscoveryClient() (discovery.CachedDiscoveryInterface, error) {
	dc, err := discovery.NewDiscoveryClientForConfig(r.config)
	if err != nil {
		return nil, err
	}
	return memory.NewMemCacheClient(dc), nil
}

func (r *fluxRestClientGetter) ToRESTMapper() (meta.RESTMapper, error) {
	cached, err := r.ToDiscoveryClient()
	if err != nil {
		return nil, err
	}
	return restmapper.NewDeferredDiscoveryRESTMapper(cached), nil
}

func (r *fluxRestClientGetter) ToRawKubeConfigLoader() clientcmd.ClientConfig {
	cfg := clientcmdapi.NewConfig()
	cluster := clientcmdapi.NewCluster()
	cluster.Server = r.config.Host
	cluster.CertificateAuthorityData = r.config.CAData
	cfg.Clusters["target"] = cluster

	authInfo := clientcmdapi.NewAuthInfo()
	authInfo.Token = r.config.BearerToken
	authInfo.ClientCertificateData = r.config.CertData
	authInfo.ClientKeyData = r.config.KeyData
	cfg.AuthInfos["target"] = authInfo

	context := clientcmdapi.NewContext()
	context.Cluster = "target"
	context.AuthInfo = "target"
	context.Namespace = r.namespace
	cfg.Contexts["target"] = context
	cfg.CurrentContext = "target"

	return clientcmd.NewDefaultClientConfig(*cfg, &clientcmd.ConfigOverrides{})
}
