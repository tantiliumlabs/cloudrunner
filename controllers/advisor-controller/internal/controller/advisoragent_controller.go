package controller

import (
	"context"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/tantiliumlabs/cloudrunner/controllers/advisor-controller/api/v1alpha1"
	"github.com/tantiliumlabs/cloudrunner/controllers/advisor-controller/internal/deployer"
)

// AdvisorAgentReconciler reconciles AdvisorAgent resources.
// It runs in the global cluster and deploys app-advisor-srv into each tenant vCluster.
type AdvisorAgentReconciler struct {
	client.Client
	hostClient kubernetes.Interface
}

func NewReconciler(c client.Client, hostClient kubernetes.Interface) *AdvisorAgentReconciler {
	return &AdvisorAgentReconciler{Client: c, hostClient: hostClient}
}

func (r *AdvisorAgentReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.AdvisorAgent{}).
		Complete(r)
}

// Reconcile deploys or updates the app-advisor-srv Deployment in the target vCluster.
func (r *AdvisorAgentReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var agent v1alpha1.AdvisorAgent
	if err := r.Get(ctx, req.NamespacedName, &agent); err != nil {
		if errors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	logger.Info("reconciling AdvisorAgent", "tenant", agent.Spec.TenantID, "vcluster", agent.Spec.VClusterID)

	// Update phase to Deploying.
	if err := r.setPhase(ctx, &agent, "Deploying", ""); err != nil {
		return ctrl.Result{}, err
	}

	// Deploy into the target vCluster.
	if err := deployer.Deploy(ctx, r.hostClient, &agent); err != nil {
		logger.Error(err, "failed to deploy advisor", "tenant", agent.Spec.TenantID)
		if phaseErr := r.setPhase(ctx, &agent, "Failed", fmt.Sprintf("deploy error: %v", err)); phaseErr != nil {
			logger.Error(phaseErr, "failed to update phase")
		}
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}

	// Update phase to Ready.
	now := metav1.Now()
	agent.Status.Phase = "Ready"
	agent.Status.Message = "app-advisor-srv deployed successfully"
	agent.Status.LastSyncedAt = &now
	agent.Status.Endpoint = "http://app-advisor-srv.kubeopera-system.svc.cluster.local:8105"
	if err := r.Status().Update(ctx, &agent); err != nil {
		return ctrl.Result{}, err
	}

	logger.Info("advisor deployed successfully", "tenant", agent.Spec.TenantID)
	return ctrl.Result{RequeueAfter: 5 * time.Minute}, nil
}

func (r *AdvisorAgentReconciler) setPhase(ctx context.Context, agent *v1alpha1.AdvisorAgent, phase, msg string) error {
	agent.Status.Phase = phase
	agent.Status.Message = msg
	return r.Status().Update(ctx, agent)
}
