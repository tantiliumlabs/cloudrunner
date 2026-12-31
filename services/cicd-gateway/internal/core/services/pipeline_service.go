package services

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/ports"
)

// ErrUnauthorized is returned by VerifyPipelineToken on any mismatch --
// deliberately not distinguishing "wrong token" from "no such pipeline".
var ErrUnauthorized = errors.New("unauthorized")

var (
	// ErrNotFound: no such pipeline/run for this tenant (another tenant's
	// is indistinguishable from a nonexistent one).
	ErrNotFound = errors.New("not found")
	// ErrConflict: valid request, wrong state (e.g. approving a gate
	// that isn't waiting, or a repository another tenant registered).
	ErrConflict = errors.New("conflict")
	// ErrForbidden: the caller isn't an approver for this environment.
	ErrForbidden = errors.New("forbidden")
	// ErrInvalid: a request that can never succeed as sent.
	ErrInvalid = errors.New("invalid request")
)

// PipelineService contains business logic for managing pipelines and their
// runs. Every tenant-facing method takes an explicit tenantID -- this
// service has no notion of JWTs/sessions itself; the caller (kubeopera-api,
// the only trusted holder of this service's platform API key) resolves the
// tenant from the request's JWT and asserts it here. A tenant's own
// external CI, by contrast, never has a tenantID at all -- it authenticates
// with a per-pipeline report token instead (see hashReportToken/
// VerifyPipelineToken).
type PipelineService struct {
	repo      ports.PipelineRepository
	publisher ports.EventPublisher
	// secrets seals engine=argo pipelines' webhook secrets; nil disables
	// creating argo pipelines.
	secrets *SecretBox

	// Optional: commit statuses for platform runs (WithGitHost).
	gitHost ports.GitHost
	// defaultGitopsRepository fills platform environments with no gitops
	// repository (see WithDefaultGitopsRepository).
	defaultGitopsRepository string
	runURL                  string

	// Optional: run status announcements (WithNotifier).
	notifier ports.RunNotifier
}

// NewPipelineService creates a PipelineService. secrets may be nil.
func NewPipelineService(repo ports.PipelineRepository, publisher ports.EventPublisher, secrets *SecretBox) *PipelineService {
	return &PipelineService{repo: repo, publisher: publisher, secrets: secrets}
}

// publishRun is best-effort: a broker outage never fails the request.
func (s *PipelineService) publishRun(ctx context.Context, run *domain.PipelineRun) {
	if s.publisher != nil {
		_ = s.publisher.PublishRunEvent(ctx, run)
	}
}

func (s *PipelineService) publishEvent(ctx context.Context, routingKey string, payload interface{}) {
	if s.publisher != nil {
		_ = s.publisher.PublishEvent(ctx, routingKey, payload)
	}
}

// generateReportToken returns a fresh random token and its stored hash.
// The plaintext is handed back to the caller (CreatePipeline's response)
// exactly once and never persisted; only the hash is stored, so a
// database leak alone doesn't expose usable tokens.
func generateReportToken() (plaintext, hash string, err error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", err
	}
	plaintext = base64.RawURLEncoding.EncodeToString(buf)
	return plaintext, hashReportToken(plaintext), nil
}

func hashReportToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// CreatedPipeline is CreatePipeline's result. ReportToken (engine=external)
// and WebhookSecret (engine=argo) are plaintext secrets returned this one
// time only; neither is ever retrievable again.
type CreatedPipeline struct {
	Pipeline      *domain.Pipeline
	ReportToken   string
	WebhookSecret string
}

// CreatePipeline persists a new pipeline definition owned by tenantID.
//
// engine=external (the default): returns a report token for the tenant's
// own CI (see generateReportToken). Idempotent by repository *within the
// tenant*: a repeat call for a repository this tenant already registered
// returns that pipeline (with no new token) instead of creating a
// duplicate -- what lets a github-source app deploy call this
// unconditionally on every first build. A repository registered by a
// different tenant is a conflict; it used to hand back that other tenant's
// pipeline.
//
// engine=argo: never idempotent (several argo pipelines may share a
// repository, e.g. one per branch -- each webhook is matched by its own
// secret), and gets a fresh webhook secret instead of a report token: argo
// runs are reported by build-service only, never by a tenant-held token.
func (s *PipelineService) CreatePipeline(ctx context.Context, tenantID string, p *domain.Pipeline) (*CreatedPipeline, error) {
	// Platform pipelines verify webhooks with the platform-wide secret,
	// so a tenant-facing caller must never be able to create one.
	if tenantID == domain.PlatformTenantID {
		return nil, fmt.Errorf("%w: tenant %q is reserved", ErrInvalid, tenantID)
	}
	return s.createPipeline(ctx, tenantID, p)
}

// CreatePlatformPipeline creates a pipeline owned by the platform itself.
// Only for trusted platform callers (pipelines.yaml sync, super-admin).
func (s *PipelineService) CreatePlatformPipeline(ctx context.Context, p *domain.Pipeline) (*CreatedPipeline, error) {
	return s.createPipeline(ctx, domain.PlatformTenantID, p)
}

func (s *PipelineService) createPipeline(ctx context.Context, tenantID string, p *domain.Pipeline) (*CreatedPipeline, error) {
	p.Repository = domain.NormalizeRepository(p.Repository)
	if p.Engine == "" {
		p.Engine = domain.EngineExternal
	}
	if p.Branch == "" {
		p.Branch = "main"
	}
	if p.Branches == nil {
		p.Branches = []string{}
	}
	if p.Paths == nil {
		p.Paths = []string{}
	}
	now := time.Now().UTC()
	p.TenantID = tenantID
	p.CreatedAt = now
	p.UpdatedAt = now

	out := &CreatedPipeline{Pipeline: p}
	switch p.Engine {
	case domain.EngineExternal:
		if existing, err := s.repo.FindPipelineByRepository(ctx, p.Repository); err == nil && existing != nil {
			if existing.TenantID != tenantID {
				return nil, fmt.Errorf("%w: repository %s is already registered", ErrConflict, p.Repository)
			}
			out.Pipeline = existing
			return out, nil
		}
		p.Environments = nil
		token, hash, err := generateReportToken()
		if err != nil {
			return nil, fmt.Errorf("generate report token: %w", err)
		}
		p.ReportTokenHash = hash
		out.ReportToken = token

	case domain.EngineArgo:
		if err := validateArgoPipeline(p); err != nil {
			return nil, err
		}
		if tenantID == domain.PlatformTenantID {
			// Verified with the shared platform secret (WebhookService.
			// WithPlatformSecret): no secret of its own to hand out.
			break
		}
		secret, _, err := generateReportToken()
		if err != nil {
			return nil, fmt.Errorf("generate webhook secret: %w", err)
		}
		sealed, err := s.secrets.Seal(secret)
		if err != nil {
			return nil, err
		}
		p.WebhookSecretEnc = sealed
		out.WebhookSecret = secret

	default:
		return nil, fmt.Errorf("%w: unknown engine %q", ErrInvalid, p.Engine)
	}

	if err := s.repo.CreatePipeline(ctx, p); err != nil {
		return nil, err
	}
	return out, nil
}

// validateArgoPipeline fills defaults and rejects definitions a run could
// never execute. Environment ownership was already checked by
// kubeopera-api against the tenant's own apps.
func validateArgoPipeline(p *domain.Pipeline) error {
	if p.Repository == "" {
		return fmt.Errorf("%w: repository is required", ErrInvalid)
	}
	if p.Provider != domain.ProviderGitHub && p.Provider != domain.ProviderGitLab {
		return fmt.Errorf("%w: provider must be github or gitlab", ErrInvalid)
	}
	if p.DockerfilePath == "" {
		p.DockerfilePath = "Dockerfile"
	}
	if p.ScanSeverity == "" {
		p.ScanSeverity = "CRITICAL,HIGH"
	}
	for _, sev := range strings.Split(p.ScanSeverity, ",") {
		switch sev {
		case "CRITICAL", "HIGH", "MEDIUM", "LOW", "UNKNOWN":
		default:
			return fmt.Errorf("%w: unknown scan severity %q", ErrInvalid, sev)
		}
	}
	if p.ImageRepo != "" && p.TenantID != domain.PlatformTenantID {
		return fmt.Errorf("%w: only platform pipelines choose their image repository", ErrInvalid)
	}
	if p.TenantID != domain.PlatformTenantID && (len(p.BuildArgs) > 0 || p.TagSuffix != "") {
		return fmt.Errorf("%w: build settings are for platform pipelines only", ErrInvalid)
	}
	if err := domain.ValidateBuildSettings(p.BuildArgs, p.TagSuffix); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if p.BuildArgs == nil {
		p.BuildArgs = map[string]string{} // stored as {}, not null
	}
	for _, pattern := range p.Paths {
		if !domain.ValidPathPattern(pattern) {
			return fmt.Errorf("%w: path filter %q is not a repository-relative glob", ErrInvalid, pattern)
		}
	}
	if p.TestCommand != "" && p.TestImage == "" {
		return fmt.Errorf("%w: a test command needs a test image", ErrInvalid)
	}
	seen := map[string]bool{}
	for i := range p.Environments {
		e := &p.Environments[i]
		if e.IsGitops() {
			if p.TenantID != domain.PlatformTenantID {
				return fmt.Errorf("%w: gitops environments are for platform pipelines only", ErrInvalid)
			}
			if e.Name == "" || e.GitopsRepository == "" || e.GitopsPath == "" || e.ImageName == "" ||
				e.Namespace == "" || e.Deployment == "" {
				return fmt.Errorf("%w: environment %d needs a name, gitops repository, path, image name, namespace and deployment", ErrInvalid, i+1)
			}
			if e.GitopsBranch == "" {
				e.GitopsBranch = "main"
			}
		} else if e.Target != "" {
			return fmt.Errorf("%w: environment %d: unknown target %q", ErrInvalid, i+1, e.Target)
		} else if e.Name == "" || e.AppID == "" || e.CloudSpaceID == "" {
			return fmt.Errorf("%w: environment %d needs a name, app and Cloud Space", ErrInvalid, i+1)
		}
		if seen[e.Name] {
			return fmt.Errorf("%w: environment %q is listed twice", ErrInvalid, e.Name)
		}
		seen[e.Name] = true
		if e.ApprovalTimeoutHours <= 0 {
			e.ApprovalTimeoutHours = 72
		}
	}
	return nil
}

// GetPipelineUnscoped resolves a pipeline by ID alone, with no tenant
// check -- used by PipelineTokenAuthByPipelineID's trusted-caller
// (X-Api-Key) fallback, where the caller is the platform's own server
// (e.g. build-service reporting a Kaniko build's progress) rather than a
// tenant-authenticated request, so there is no tenant identity on the
// request to scope against in the first place.
func (s *PipelineService) GetPipelineUnscoped(ctx context.Context, id string) (*domain.Pipeline, error) {
	return s.repo.GetPipelineUnscoped(ctx, id)
}

// GetPipelineRunSummary returns aggregated run statistics for a single
// pipeline, all-time (unlike GetTenantRunSummary's rolling 7-day window --
// a single pipeline's own history is usually sparse enough that a 7-day
// cutoff would hide more than it clarifies).
func (s *PipelineService) GetPipelineRunSummary(ctx context.Context, pipelineID string) (*domain.RunSummary, error) {
	return s.repo.GetPipelineRunSummary(ctx, pipelineID)
}

// PipelineChanges is a partial update; nil fields are left unchanged.
type PipelineChanges struct {
	Name              *string
	Repository        *string
	Branch            *string
	Provider          *domain.GitProvider
	Branches          *[]string
	Paths             *[]string
	TriggerEvents     *[]string
	DockerfilePath    *string
	BuildContext      *string
	TestImage         *string
	TestCommand       *string
	ScanSeverity      *string
	ScanIgnoreUnfixed *bool
	SignImage         *bool
	// ImageRepo: platform pipelines only (validateArgoPipeline).
	ImageRepo *string
	// BuildArgs (replaced as a whole) and TagSuffix: platform pipelines only.
	BuildArgs    *map[string]string
	TagSuffix    *string
	Environments *[]domain.PipelineEnvironment
}

// UpdatePipeline applies changes to a pipeline and returns the updated
// row. Re-fetches first, tenant-scoped, so this both enforces ownership
// and preserves unrelated columns (created_at, report_token_hash, ...).
func (s *PipelineService) UpdatePipeline(ctx context.Context, tenantID, id string, c PipelineChanges) (*domain.Pipeline, error) {
	p, err := s.repo.GetPipeline(ctx, tenantID, id)
	if err != nil {
		return nil, ErrNotFound
	}
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = *v
		}
	}
	set(&p.Name, c.Name)
	set(&p.Branch, c.Branch)
	if c.Repository != nil {
		p.Repository = domain.NormalizeRepository(*c.Repository)
	}
	if c.Provider != nil {
		p.Provider = *c.Provider
	}
	if p.Engine == domain.EngineArgo {
		if c.Branches != nil {
			p.Branches = *c.Branches
		}
		if c.Paths != nil {
			p.Paths = *c.Paths
		}
		if c.TriggerEvents != nil {
			p.TriggerEvents = *c.TriggerEvents
		}
		set(&p.DockerfilePath, c.DockerfilePath)
		set(&p.BuildContext, c.BuildContext)
		set(&p.TestImage, c.TestImage)
		set(&p.TestCommand, c.TestCommand)
		set(&p.ScanSeverity, c.ScanSeverity)
		set(&p.ImageRepo, c.ImageRepo)
		set(&p.TagSuffix, c.TagSuffix)
		if c.BuildArgs != nil {
			p.BuildArgs = *c.BuildArgs
		}
		if c.ScanIgnoreUnfixed != nil {
			p.ScanIgnoreUnfixed = *c.ScanIgnoreUnfixed
		}
		if c.SignImage != nil {
			p.SignImage = *c.SignImage
		}
		if c.Environments != nil {
			p.Environments = *c.Environments
		}
		if err := validateArgoPipeline(p); err != nil {
			return nil, err
		}
	}
	p.UpdatedAt = time.Now().UTC()
	if err := s.repo.UpdatePipeline(ctx, p); err != nil {
		return nil, err
	}
	if p.Engine == domain.EngineArgo && c.Environments != nil {
		if err := s.repo.ReplaceEnvironments(ctx, p.ID, p.Environments); err != nil {
			return nil, fmt.Errorf("replace environments: %w", err)
		}
	}
	return s.repo.GetPipeline(ctx, tenantID, id)
}

// GetPipeline fetches a pipeline by ID, scoped to tenantID.
func (s *PipelineService) GetPipeline(ctx context.Context, tenantID, id string) (*domain.Pipeline, error) {
	return s.repo.GetPipeline(ctx, tenantID, id)
}

// VerifyPipelineToken resolves pipelineID with no tenant check (this is the
// one call site with no tenant identity at all -- see GetPipelineUnscoped)
// and confirms token matches its stored hash in constant time. Returns
// pkgerrors.ErrUnauthorized on any mismatch, deliberately not
// distinguishing "wrong token" from "no such pipeline" in the error.
func (s *PipelineService) VerifyPipelineToken(ctx context.Context, pipelineID, token string) (*domain.Pipeline, error) {
	p, err := s.repo.GetPipelineUnscoped(ctx, pipelineID)
	if err != nil {
		return nil, ErrUnauthorized
	}
	given := hashReportToken(token)
	if subtle.ConstantTimeCompare([]byte(given), []byte(p.ReportTokenHash)) != 1 {
		return nil, ErrUnauthorized
	}
	return p, nil
}

// FindPipelineByRepository looks up a registered pipeline by repository
// (compared in normalized "owner/repo" form, see domain.NormalizeRepository)
// -- used by WebhookService to link an incoming webhook event to the
// pipeline it belongs to. Deliberately unscoped by tenant (see the port
// interface doc).
func (s *PipelineService) FindPipelineByRepository(ctx context.Context, repository string) (*domain.Pipeline, error) {
	return s.repo.FindPipelineByRepository(ctx, repository)
}

// ListPipelines returns paginated pipelines for a tenant.
func (s *PipelineService) ListPipelines(ctx context.Context, tenantID, clusterID string, page, limit int) ([]*domain.Pipeline, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	if page <= 0 {
		page = 1
	}
	return s.repo.ListPipelines(ctx, tenantID, clusterID, page, limit)
}

// PipelineWithLatestRun is a pipeline and its newest run; LatestRun is
// nil (JSON null) when the pipeline has never run.
type PipelineWithLatestRun struct {
	*domain.Pipeline
	LatestRun *domain.PipelineRun `json:"latest_run"`
}

// ListPipelinesWithLatestRun is ListPipelines with each pipeline's newest
// run, so a list page needs one request instead of one per pipeline.
func (s *PipelineService) ListPipelinesWithLatestRun(ctx context.Context, tenantID, clusterID string, page, limit int) ([]PipelineWithLatestRun, error) {
	ps, err := s.ListPipelines(ctx, tenantID, clusterID, page, limit)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(ps))
	for _, p := range ps {
		ids = append(ids, p.ID)
	}
	runs, err := s.repo.LatestRuns(ctx, ids)
	if err != nil {
		return nil, err
	}
	byPipeline := make(map[string]*domain.PipelineRun, len(runs))
	for _, r := range runs {
		byPipeline[r.PipelineID] = r
	}
	out := make([]PipelineWithLatestRun, 0, len(ps))
	for _, p := range ps {
		out = append(out, PipelineWithLatestRun{Pipeline: p, LatestRun: byPipeline[p.ID]})
	}
	return out, nil
}

// DeletePipeline removes a pipeline definition, scoped to tenantID.
func (s *PipelineService) DeletePipeline(ctx context.Context, tenantID, id string) error {
	return s.repo.DeletePipeline(ctx, tenantID, id)
}

// CreateRun persists a webhook-triggered pipeline run (status starts
// "queued" -- the push that triggered it has just happened, CI hasn't
// started yet) and publishes a start event.
func (s *PipelineService) CreateRun(ctx context.Context, run *domain.PipelineRun) error {
	run.Status = domain.StatusQueued
	run.StartedAt = time.Now().UTC()
	run.CreatedAt = run.StartedAt
	if err := s.repo.CreateRun(ctx, run); err != nil {
		return fmt.Errorf("create run: %w", err)
	}
	s.publishRun(ctx, run)
	s.reportCommitStatus(ctx, run)
	return nil
}

// CreateRunForPipeline persists a run created directly by a tenant's own
// CI (via POST /pipelines/{id}/runs, PipelineTokenAuth) -- status starts
// "running" rather than "queued" since the caller's CI is already
// executing by the time it makes this call.
func (s *PipelineService) CreateRunForPipeline(ctx context.Context, pipeline *domain.Pipeline, commit, branch, author, message string, triggerType domain.TriggerType) (*domain.PipelineRun, error) {
	if triggerType == "" {
		triggerType = domain.TriggerManual
	}
	now := time.Now().UTC()
	run := &domain.PipelineRun{
		PipelineID:  pipeline.ID,
		ClusterID:   pipeline.ClusterID,
		Status:      domain.StatusRunning,
		TriggerType: triggerType,
		Commit:      commit,
		Branch:      branch,
		Author:      author,
		Message:     message,
		StartedAt:   now,
		CreatedAt:   now,
	}
	if err := s.repo.CreateRun(ctx, run); err != nil {
		return nil, fmt.Errorf("create run: %w", err)
	}
	if s.publisher != nil {
		_ = s.publisher.PublishRunEvent(ctx, run)
	}
	return run, nil
}

// FindRunByCommit lets a tenant's own CI correlate with a run the push
// webhook already auto-created for the same commit, instead of creating a
// duplicate. Returns (nil, nil) if none exists yet.
func (s *PipelineService) FindRunByCommit(ctx context.Context, pipelineID, commit string) (*domain.PipelineRun, error) {
	return s.repo.FindRunByCommit(ctx, pipelineID, commit)
}

// GetRun fetches a run with its stages.
func (s *PipelineService) GetRun(ctx context.Context, id string) (*domain.PipelineRun, error) {
	return s.repo.GetRun(ctx, id)
}

// ListRunsByPipeline returns the most recent runs for a pipeline.
func (s *PipelineService) ListRunsByPipeline(ctx context.Context, pipelineID string, limit int) ([]*domain.PipelineRun, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	return s.repo.ListRunsByPipeline(ctx, pipelineID, limit)
}

// UpdateRun applies a status report -- from a tenant's own CI (PATCH
// /runs/{runId} with its report token) or from build-service mirroring an
// argo run's Workflow -- and publishes pipeline.run.<status> whenever the
// run's status actually changes.
func (s *PipelineService) UpdateRun(ctx context.Context, id string, u domain.RunUpdate) error {
	before, err := s.repo.GetRun(ctx, id)
	if err != nil {
		return ErrNotFound
	}
	previous := before.Status
	if err := s.repo.UpdateRun(ctx, id, u); err != nil {
		return err
	}
	if u.Status != "" && u.Status != previous {
		if after, err := s.repo.GetRun(ctx, id); err == nil {
			s.publishRun(ctx, after)
			s.reportCommitStatus(ctx, after)
			s.notifyRun(ctx, after, previous)
		}
	}
	return nil
}

// GetTenantRunSummary returns aggregated run statistics across a tenant's
// own pipelines only.
func (s *PipelineService) GetTenantRunSummary(ctx context.Context, tenantID string) (*domain.RunSummary, error) {
	return s.repo.GetTenantRunSummary(ctx, tenantID)
}
