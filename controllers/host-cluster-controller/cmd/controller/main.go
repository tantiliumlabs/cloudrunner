package main

import (
	"flag"
	"os"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	v1alpha1 "github.com/tantiliumlabs/cloudrunner/controllers/host-cluster-controller/api/v1alpha1"
	"github.com/tantiliumlabs/cloudrunner/controllers/host-cluster-controller/internal/clusterprovisioner"
	"github.com/tantiliumlabs/cloudrunner/controllers/host-cluster-controller/internal/controller"
	"github.com/tantiliumlabs/cloudrunner/controllers/host-cluster-controller/internal/scaffolder"
)

var scheme = runtime.NewScheme()

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(v1alpha1.AddToScheme(scheme))
}

func main() {
	var metricsAddr string
	var probeAddr string
	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "Address the metrics endpoint binds to.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "Address the health probe endpoint binds to.")
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseDevMode(os.Getenv("ENVIRONMENT") == "development")))

	restConfig := ctrl.GetConfigOrDie()

	mgr, err := ctrl.NewManager(restConfig, ctrl.Options{
		Scheme:                 scheme,
		HealthProbeBindAddress: probeAddr,
		Metrics: ctrlmetrics.Options{
			BindAddress: metricsAddr,
		},
		// Restricts the manager's own cache/watch (and therefore what its
		// client.Client can see) to kubeopera-system, the only namespace
		// this controller's own HostCluster CRs and Secrets ever live in
		// -- confirmed live: without this, controller-runtime lists/watches
		// HostCluster at cluster scope by default even though the CRD
		// itself is Namespaced, which 403'd against the deliberately
		// namespace-scoped Role in rbac.yaml ("cannot list resource
		// hostclusters ... at the cluster scope") and crash-looped the
		// whole manager on cache-sync timeout. This is what actually makes
		// that namespaced Role sufficient, rather than needing a
		// ClusterRole like tenant-controller's own (broader) RBAC.
		Cache: cache.Options{
			DefaultNamespaces: map[string]cache.Config{
				"kubeopera-system": {},
			},
		},
		// Single-instance controller -- no leader election needed yet.
		// Enable when running multiple replicas.
		LeaderElection: false,
	})
	if err != nil {
		ctrl.Log.Error(err, "unable to create manager")
		os.Exit(1)
	}

	// clusterProvisionerBaseURL unset (e.g. local dev) means Tier 2
	// (provision_vanilla/provision_eks) modes fail fast and clearly rather
	// than hanging -- see reconcileProvisioning's own nil check.
	// Tier 1 (connect_existing), this controller's only live-verified mode
	// so far, needs no cluster-provisioner at all.
	var provisioner *clusterprovisioner.Client
	if baseURL := os.Getenv("CLUSTER_PROVISIONER_BASE_URL"); baseURL != "" {
		provisioner = clusterprovisioner.NewClient(baseURL, os.Getenv("CLUSTER_PROVISIONER_API_KEY"))
	}

	// gitopsScaffolderBaseURL unset means GeneratingGitOpsTree fails fast
	// and clearly rather than hanging -- same reasoning as provisioner
	// above, just for Phase 17, Stage 4's new phase (which, unlike
	// Provisioning, every mode now passes through).
	var scaffold *scaffolder.Client
	if baseURL := os.Getenv("GITOPS_SCAFFOLDER_BASE_URL"); baseURL != "" {
		scaffold = scaffolder.NewClient(baseURL, os.Getenv("GITOPS_SCAFFOLDER_API_KEY"))
	}

	if err := controller.NewReconciler(mgr.GetClient(), mgr.GetScheme(), provisioner, scaffold).SetupWithManager(mgr); err != nil {
		ctrl.Log.Error(err, "unable to setup HostCluster controller")
		os.Exit(1)
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		ctrl.Log.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		ctrl.Log.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	ctrl.Log.Info("starting host-cluster-controller")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		ctrl.Log.Error(err, "problem running manager")
		os.Exit(1)
	}
}
