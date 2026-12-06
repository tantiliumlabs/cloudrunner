package services

import (
	"context"
	"fmt"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	pkgerrors "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/pkg/errors"
)

// Image rollout phases, as reported to CI/CD promotion (build-service's
// deploy step). Only "ready", "failed" and "superseded" are terminal.
const (
	RolloutPhaseSyncing     = "syncing"     // CR spec not yet pushed to git / wired into Flux
	RolloutPhaseProgressing = "progressing" // Flux applying, or pods rolling
	RolloutPhaseReady       = "ready"       // every replica runs the requested image
	RolloutPhaseFailed      = "failed"      // the Deployment's own progress deadline was exceeded, or a job-on-deploy run failed
	RolloutPhaseSuperseded  = "superseded"  // something newer replaced the requested image
)

// ImageRollout is how far one specific image has rolled out for an app.
type ImageRollout struct {
	Phase           string `json:"phase"`
	Message         string `json:"message,omitempty"`
	Image           string `json:"image"`
	ReplicasDesired int32  `json:"replicas_desired"`
	ReplicasUpdated int32  `json:"replicas_updated"`
	ReplicasReady   int32  `json:"replicas_ready"`
}

// SetAppImage points an existing app at a new image through the normal
// GitOps update path (KubeOperaApp CR -> app-controller -> git -> Flux in
// the app's vCluster) and returns the CR generation that carries it, which
// ImageRolloutStatus later uses to tell this change's rollout apart from an
// earlier one. An app that is still being created returns a conflict --
// the caller (a CI/CD deploy step) retries until it's ready.
func (s *AppService) SetAppImage(ctx context.Context, appID, tenantID, image string) (int64, error) {
	if image == "" {
		return 0, pkgerrors.NewValidationError("image is required")
	}

	app, err := s.getAppSynced(ctx, appID, tenantID)
	if err != nil {
		return 0, err
	}
	if app.Status == models.AppStatusCreating {
		return 0, pkgerrors.NewConflictError("app is still being created")
	}

	app.Image = image
	if err := s.UpdateApp(models.WithDeployKind(ctx, models.DeployKindImage, nil), app, tenantID); err != nil {
		return 0, err
	}

	if s.crClient == nil {
		return 0, nil
	}
	st, err := s.crClient.GetKubeOperaAppStatus(ctx, app.Name, app.Namespace, app.ID)
	if err != nil {
		return 0, fmt.Errorf("read KubeOperaApp generation: %w", err)
	}
	return st.Generation, nil
}

// ImageRolloutStatus reports whether image -- set by SetAppImage at CR
// generation `generation` -- is fully rolled out. Unlike GetDeployStatus
// (which answers "is the app up?"), this never reports ready on the
// strength of a previous version still running: the CR must have observed
// the generation, and every replica of the Deployment must be on image.
func (s *AppService) ImageRolloutStatus(ctx context.Context, appID, tenantID, image string, generation int64) (*ImageRollout, error) {
	app, err := s.appRepo.FindByID(ctx, appID, tenantID)
	if err != nil {
		return nil, pkgerrors.NewNotFoundError("app not found")
	}

	out := &ImageRollout{Image: image, Phase: RolloutPhaseSyncing}

	if s.crClient != nil {
		st, err := s.crClient.GetKubeOperaAppStatus(ctx, app.Name, app.Namespace, app.ID)
		if err != nil {
			out.Message = "waiting for GitOps sync to start"
			return out, nil
		}
		if st.SpecImage != "" && st.SpecImage != image {
			out.Phase = RolloutPhaseSuperseded
			out.Message = fmt.Sprintf("app now targets %s", st.SpecImage)
			return out, nil
		}
		if st.ObservedGeneration < generation || st.Phase != "Ready" {
			out.Message = "pushing manifests to git"
			if st.Message != "" {
				out.Message = st.Message
			}
			return out, nil
		}
	}

	if s.k8sService == nil {
		out.Phase = RolloutPhaseReady
		out.Message = "no cluster access configured to verify the rollout"
		return out, nil
	}

	out.Phase = RolloutPhaseProgressing
	if app.EffectiveKind().IsBatch() {
		s.batchImageRollout(ctx, app, image, out)
		return out, nil
	}

	rs, err := s.k8sService.GetRolloutStatus(ctx, app.CloudSpaceID, app.TenantCRName, app.Namespace, app.Name)
	if err != nil {
		out.Message = "vCluster unreachable: " + err.Error()
		return out, nil
	}
	if rs == nil {
		out.Message = "waiting for Flux to create the Deployment"
		return out, nil
	}

	out.ReplicasDesired = rs.DesiredReplicas
	out.ReplicasUpdated = rs.UpdatedReplicas
	out.ReplicasReady = rs.AvailableReplicas

	switch {
	case rs.Image != image:
		out.Message = "waiting for Flux to apply the new image"
	case rs.ProgressDeadlineExceeded:
		out.Phase = RolloutPhaseFailed
		out.Message = "rollout stalled: " + rs.Message
	case rs.ObservedGeneration < rs.Generation,
		rs.UpdatedReplicas < rs.DesiredReplicas,
		rs.TotalReplicas > rs.UpdatedReplicas,
		rs.AvailableReplicas < rs.UpdatedReplicas:
		out.Message = fmt.Sprintf("rolling out: %d/%d updated, %d available", rs.UpdatedReplicas, rs.DesiredReplicas, rs.AvailableReplicas)
	default:
		out.Phase = RolloutPhaseReady
		out.Message = fmt.Sprintf("%d/%d replicas running %s", rs.AvailableReplicas, rs.DesiredReplicas, image)
	}
	return out, nil
}

// batchImageRollout finishes a job's rollout, with no replicas to count. A
// cron or on-demand job is ready once the live CronJob carries the image, so
// the next run uses it. A job-on-deploy is the release step itself, so it is
// ready only when the run on this image has succeeded: a deploy that follows
// it must not start before, say, its migrations have finished.
func (s *AppService) batchImageRollout(ctx context.Context, app *models.App, image string, out *ImageRollout) {
	if _, ok := s.k8sService.(ports.BatchStatusReader); !ok {
		out.Phase = RolloutPhaseReady
		out.Message = "no cluster access configured to verify the rollout"
		return
	}
	live, err := s.liveStatus(ctx, app)
	switch {
	case err != nil:
		out.Message = "vCluster unreachable: " + err.Error()
		return
	case live == nil:
		out.Message = "waiting for Flux to create the job"
		return
	case live.Image != image:
		out.Message = "waiting for Flux to apply the new image"
		return
	}
	if app.EffectiveKind() != models.AppKindJobOnDeploy {
		out.Phase = RolloutPhaseReady
		out.Message = "the next run uses " + image
		return
	}
	switch live.Status {
	case models.AppStatusSucceeded:
		out.Phase = RolloutPhaseReady
		out.Message = "the job ran successfully on " + image
	case models.AppStatusFailed:
		out.Phase = RolloutPhaseFailed
		out.Message = "the job failed on " + image
	case models.AppStatusCancelled:
		out.Phase = RolloutPhaseFailed
		out.Message = "the job was cancelled on " + image
	case models.AppStatusDeploying:
		out.Message = "waiting for Flux to apply the new release"
	default:
		out.Message = "the job is running on " + image
	}
}
