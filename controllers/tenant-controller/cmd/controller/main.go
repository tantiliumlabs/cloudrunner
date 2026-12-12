package main

import (
	"flag"
	"os"
	"strings"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	v1alpha1 "github.com/tantiliumlabs/cloudrunner/controllers/tenant-controller/api/v1alpha1"
	"github.com/tantiliumlabs/cloudrunner/controllers/tenant-controller/internal/controller"
	helmclient "github.com/tantiliumlabs/cloudrunner/controllers/tenant-controller/internal/helm"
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

	// Host namespaces whose pods may reach tenant workloads (comma-separated).
	if v := strings.TrimSpace(os.Getenv("TENANT_INGRESS_NAMESPACES")); v != "" {
		var namespaces []string
		for _, ns := range strings.Split(v, ",") {
			if ns = strings.TrimSpace(ns); ns != "" {
				namespaces = append(namespaces, ns)
			}
		}
		helmclient.AllowedIngressNamespaces = namespaces
	}
	// Source ranges that may too: the nodes, when the ingress controller runs
	// on the host network.
	cidrs, err := helmclient.ParseCIDRs(os.Getenv("TENANT_INGRESS_CIDRS"))
	if err != nil {
		ctrl.Log.Error(err, "TENANT_INGRESS_CIDRS")
		os.Exit(1)
	}
	helmclient.AllowedIngressCIDRs = cidrs

	restConfig := ctrl.GetConfigOrDie()

	mgr, err := ctrl.NewManager(restConfig, ctrl.Options{
		Scheme:                 scheme,
		HealthProbeBindAddress: probeAddr,
		Metrics: ctrlmetrics.Options{
			BindAddress: metricsAddr,
		},
		// Single-instance controller — no leader election needed for Phase 14.
		// Enable when running multiple replicas.
		LeaderElection: false,
	})
	if err != nil {
		ctrl.Log.Error(err, "unable to create manager")
		os.Exit(1)
	}

	if err := controller.NewReconciler(mgr.GetClient(), mgr.GetScheme(), restConfig).SetupWithManager(mgr); err != nil {
		ctrl.Log.Error(err, "unable to setup Tenant controller")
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

	ctrl.Log.Info("starting tenant-controller")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		ctrl.Log.Error(err, "problem running manager")
		os.Exit(1)
	}
}
