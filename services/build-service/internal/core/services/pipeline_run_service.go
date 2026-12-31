package services

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/adapters/cicdgateway"
	githubadapter "github.com/tantiliumlabs/cloudrunner/services/build-service/internal/adapters/github"
	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/ports"
)

// Errors returned by PipelineRunService, mapped to HTTP statuses by the
// handler.
var (
	ErrRunNotFound     = errors.New("run not found")
	ErrRunFinished     = errors.New("run already finished")
	ErrInvalidRun      = errors.New("invalid run request")
	ErrRunUnauthorized = errors.New("unauthorized")
	ErrNotConfigured   = errors.New("not configured")
)

// excerptLines is how much of a stage's log tail goes into cicd-gateway's
// log_excerpt -- enough for at-a-glance triage, not a log store.
const excerptLines = 20

// runReporter is the part of the cicd-gateway client the run mirror uses.
type runReporter interface {
	ReportRun(ctx context.Context, runID string, report cicdgateway.RunReport) error
}

// PipelineRunService executes engine=argo pipeline runs on Argo Workflows:
// it submits each run from the kubeopera-ci-pipeline WorkflowTemplate,
// mirrors the Workflow's progress into cicd-gateway's run/stage records,
// controls runs (approval-gate resume, stop, cancel), and serves the
// deploy step's callbacks -- which change an environment's app image
// through kubeopera-api, never by touching a cluster from the pipeline.
type PipelineRunService struct {
	repo     ports.ExecutionRepository
	engine   ports.WorkflowEngine
	secrets  ports.CISecrets
	deployer ports.AppDeployer
	reporter runReporter
	// callbackURL is this service's in-cluster base URL as the deploy
	// step's pod reaches it.
	callbackURL string

	// Platform pipelines (WithPlatform); nil = refused.
	platform    *PlatformConfig
	platformGit ports.PlatformGit
	deployments ports.DeploymentReader

	mu sync.Mutex
	// lastReport/excerpts de-duplicate reports per run and keep log
	// excerpts once fetched (cicd-gateway's stage upsert overwrites
	// log_excerpt on every report, so they must be re-sent each time).
	lastReport map[string]string
	excerpts   map[string]map[string]string
}

// NewPipelineRunService creates a PipelineRunService. deployer and reporter
// may be nil (deploys then fail with ErrNotConfigured; progress isn't
// mirrored).
func NewPipelineRunService(repo ports.ExecutionRepository, engine ports.WorkflowEngine, secrets ports.CISecrets, deployer ports.AppDeployer, reporter runReporter, callbackURL string) *PipelineRunService {
	return &PipelineRunService{
		repo: repo, engine: engine, secrets: secrets, deployer: deployer, reporter: reporter,
		callbackURL: strings.TrimRight(callbackURL, "/"),
		lastReport:  map[string]string{},
		excerpts:    map[string]map[string]string{},
	}
}

// StartRunRequest is cicd-gateway's POST /api/v1/pipeline-runs body.
type StartRunRequest struct {
	RunID    string                  `json:"run_id"`
	Commit   string                  `json:"commit"`
	Branch   string                  `json:"branch"`
	Pipeline domain.PipelineSnapshot `json:"pipeline"`
	// ChecksOnly: a pull request run, sent with no environments.
	ChecksOnly bool `json:"checks_only,omitempty"`
}

var (
	envNameRe   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)
	commitRe    = regexp.MustCompile(`^[0-9a-f]{7,64}$`)
	nonSlugRe   = regexp.MustCompile(`[^a-z0-9-]+`)
	severityRe  = regexp.MustCompile(`^(CRITICAL|HIGH|MEDIUM|LOW|UNKNOWN)(,(CRITICAL|HIGH|MEDIUM|LOW|UNKNOWN))*$`)
	imagePathRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@-]*$`)
)

// imageName is the registry path component for a pipeline:
// "<slugified name>" under the tenant's own tenant-<id>/ namespace.
func imageName(pipelineName, pipelineID string) string {
	slug := strings.Trim(nonSlugRe.ReplaceAllString(strings.ToLower(pipelineName), "-"), "-")
	if len(slug) > 50 {
		slug = strings.Trim(slug[:50], "-")
	}
	if slug == "" {
		slug = "pipeline-" + pipelineID[:min(8, len(pipelineID))]
	}
	return slug
}

func newToken() (plain, hash string, err error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", err
	}
	plain = hex.EncodeToString(buf)
	return plain, hashToken(plain), nil
}

func hashToken(t string) string {
	sum := sha256.Sum256([]byte(t))
	return hex.EncodeToString(sum[:])
}

func validateStart(req *StartRunRequest) error {
	p := &req.Pipeline
	switch {
	case req.RunID == "" || p.ID == "" || p.TenantID == "":
		return fmt.Errorf("%w: run_id, pipeline.id and pipeline.tenant_id are required", ErrInvalidRun)
	case p.Repository == "":
		return fmt.Errorf("%w: repository is required", ErrInvalidRun)
	case p.Provider != "github" && p.Provider != "gitlab":
		return fmt.Errorf("%w: provider must be github or gitlab", ErrInvalidRun)
	case req.Commit != "" && !commitRe.MatchString(req.Commit):
		return fmt.Errorf("%w: commit must be a hex SHA", ErrInvalidRun)
	}
	if p.ScanSeverity == "" {
		p.ScanSeverity = "CRITICAL,HIGH"
	}
	if !severityRe.MatchString(p.ScanSeverity) {
		return fmt.Errorf("%w: invalid scan severity", ErrInvalidRun)
	}
	if p.DockerfilePath == "" {
		p.DockerfilePath = "Dockerfile"
	}
	if p.TestImage != "" && !imagePathRe.MatchString(p.TestImage) {
		return fmt.Errorf("%w: invalid test image", ErrInvalidRun)
	}
	for _, path := range []string{p.DockerfilePath, p.BuildContext} {
		if strings.Contains(path, "..") || strings.HasPrefix(path, "/") {
			return fmt.Errorf("%w: build paths must stay inside the repository", ErrInvalidRun)
		}
	}
	sort.Slice(p.Environments, func(i, j int) bool { return p.Environments[i].Position < p.Environments[j].Position })
	for i := range p.Environments {
		e := &p.Environments[i]
		e.Position = i
		if !envNameRe.MatchString(e.Name) || (e.AppID == "" && !e.IsGitops()) {
			return fmt.Errorf("%w: environment %d needs a valid name and app", ErrInvalidRun, i+1)
		}
	}
	return nil
}

// Start begins executing a run. Idempotent per run_id: a repeated start
// (cicd-gateway retrying) returns the existing execution's workflow.
func (s *PipelineRunService) Start(ctx context.Context, req StartRunRequest) error {
	if s.engine == nil || s.secrets == nil {
		return fmt.Errorf("%w: Argo Workflows integration", ErrNotConfigured)
	}
	if err := validateStart(&req); err != nil {
		return err
	}
	if err := s.validatePlatform(&req); err != nil {
		return err
	}
	if existing, err := s.repo.GetExecution(ctx, req.RunID); err == nil && existing != nil {
		return nil
	}
	p := req.Pipeline

	var gitSecretName, gitToken string
	var err error
	if p.IsPlatform() {
		gitSecretName, gitToken, err = s.platformGitSecret(ctx, &p)
	} else {
		gitSecretName, gitToken, err = s.secrets.PipelineGitSecret(ctx, p.TenantID, p.ID)
	}
	if err != nil {
		return fmt.Errorf("read pipeline git credentials: %w", err)
	}
	if gitSecretName == "" {
		gitSecretName = "git-creds-none" // template mounts it optional
	}

	spec := domain.RunSpec{Commit: req.Commit, Branch: req.Branch, Pipeline: p, ChecksOnly: req.ChecksOnly}
	if spec.Branch == "" {
		spec.Branch = "main"
	}
	if spec.Commit == "" {
		head, err := resolveHead(ctx, p.Provider, p.Repository, spec.Branch, gitToken)
		if err != nil {
			return fmt.Errorf("resolve head of %s: %w", spec.Branch, err)
		}
		spec.Commit = head
	}

	token, tokenHash, err := newToken()
	if err != nil {
		return err
	}
	runSuffix := strings.ReplaceAll(req.RunID, "-", "")
	exec := &domain.PipelineExecution{
		RunID:             req.RunID,
		PipelineID:        p.ID,
		TenantID:          p.TenantID,
		ImageRepo:         fmt.Sprintf("%s/tenant-%s/%s", imageRegistry, p.TenantID, imageName(p.Name, p.ID)),
		ImageTag:          fmt.Sprintf("%s-%s", spec.Commit[:min(12, len(spec.Commit))], runSuffix[:min(8, len(runSuffix))]),
		Spec:              spec,
		RunTokenHash:      tokenHash,
		DeployGenerations: map[int]int64{},
		GitopsDeploys:     map[int]domain.GitopsDeploy{},
		Status:            domain.RunQueued,
		CreatedAt:         time.Now().UTC(),
	}
	pushSecret := "tenant-" + p.TenantID + "-registry-push"
	if p.IsPlatform() {
		exec.ImageRepo = p.ImageRepo
		exec.ImageTag = platformImageTag(spec.Commit, p.TagSuffix, req.ChecksOnly)
		pushSecret = s.platform.PushSecret
	}
	if err := s.repo.CreateExecution(ctx, exec); err != nil {
		return fmt.Errorf("record execution: %w", err)
	}

	tokenSecret, err := s.secrets.CreateRunTokenSecret(ctx, req.RunID, token)
	if err != nil {
		return s.failStart(ctx, exec, fmt.Errorf("create run token secret: %w", err))
	}

	type envParam struct {
		Position         int    `json:"position"`
		Name             string `json:"name"`
		RequiresApproval bool   `json:"requires_approval"`
	}
	envs := make([]envParam, 0, len(p.Environments))
	for _, e := range p.Environments {
		envs = append(envs, envParam{Position: e.Position, Name: e.Name, RequiresApproval: e.RequiresApproval})
	}
	envJSON, _ := json.Marshal(envs)
	contextSubPath := strings.Trim(p.BuildContext, "/")
	if contextSubPath == "." {
		contextSubPath = ""
	}

	params := map[string]string{
		"run_id":              req.RunID,
		"pipeline_id":         p.ID,
		"tenant_id":           p.TenantID,
		"repo_url":            p.CloneURL(),
		"commit":              spec.Commit,
		"git_auth_user":       p.GitAuthUser(),
		"git_secret_name":     gitSecretName,
		"dockerfile":          p.DockerfilePath,
		"context_sub_path":    contextSubPath,
		"image_repo":          exec.ImageRepo,
		"image_tag":           exec.ImageTag,
		"push_secret_name":    pushSecret,
		"test_command":        p.TestCommand,
		"scan_severity":       p.ScanSeverity,
		"scan_ignore_unfixed": strconv.FormatBool(p.ScanIgnoreUnfixed),
		"environments":        string(envJSON),
		"env_count":           strconv.Itoa(len(envs)),
		"run_token_secret":    tokenSecret,
	}
	if p.TestImage != "" {
		params["test_image"] = p.TestImage
	}
	if len(p.BuildArgs) > 0 {
		params["build_args"] = buildArgLines(p.BuildArgs)
	}
	if s.callbackURL != "" {
		params["callback_url"] = s.callbackURL
	}

	wfName, err := s.engine.Submit(ctx, ports.WorkflowSubmission{
		RunID: req.RunID, PipelineID: p.ID, TenantID: p.TenantID, Parameters: params,
	})
	if err != nil {
		_ = s.secrets.DeleteRunTokenSecret(ctx, req.RunID)
		return s.failStart(ctx, exec, fmt.Errorf("submit workflow: %w", err))
	}
	exec.WorkflowName = wfName
	if err := s.repo.UpdateExecution(ctx, exec); err != nil {
		slog.Error("record workflow name", "run_id", req.RunID, "workflow", wfName, "error", err)
	}

	s.report(ctx, req.RunID, cicdgateway.RunReport{
		Commit:       spec.Commit,
		WorkflowName: wfName,
		ImageRef:     exec.ImageRef(),
	}, false)
	return nil
}

func (s *PipelineRunService) failStart(ctx context.Context, exec *domain.PipelineExecution, err error) error {
	now := time.Now().UTC()
	exec.Status = domain.RunFailed
	exec.FinishedAt = &now
	_ = s.repo.UpdateExecution(ctx, exec)
	return err
}

func resolveHead(ctx context.Context, provider, repository, branch, token string) (string, error) {
	if provider == "gitlab" {
		return githubadapter.ResolveGitLabHeadCommit(ctx, repository, branch, token)
	}
	head, err := githubadapter.ResolveHeadCommit(ctx, repository, branch, token)
	if err != nil {
		return "", err
	}
	return head.SHA, nil
}

// StoreGitCredentials saves a pipeline's repository token.
func (s *PipelineRunService) StoreGitCredentials(ctx context.Context, tenantID, pipelineID, token string) error {
	if s.secrets == nil {
		return fmt.Errorf("%w: Argo Workflows integration", ErrNotConfigured)
	}
	if tenantID == "" || pipelineID == "" || token == "" {
		return fmt.Errorf("%w: tenant_id, pipeline id and git_token are required", ErrInvalidRun)
	}
	return s.secrets.EnsurePipelineGitSecret(ctx, tenantID, pipelineID, token)
}

// DeleteGitCredentials removes a pipeline's repository token.
func (s *PipelineRunService) DeleteGitCredentials(ctx context.Context, pipelineID string) error {
	if s.secrets == nil {
		return nil
	}
	return s.secrets.DeletePipelineGitSecret(ctx, pipelineID)
}

func (s *PipelineRunService) activeExecution(ctx context.Context, runID string) (*domain.PipelineExecution, error) {
	exec, err := s.repo.GetExecution(ctx, runID)
	if err != nil || exec == nil {
		return nil, ErrRunNotFound
	}
	if domain.IsRunTerminal(exec.Status) {
		return nil, ErrRunFinished
	}
	if exec.WorkflowName == "" {
		return nil, fmt.Errorf("%w: run has no workflow yet", ErrRunFinished)
	}
	return exec, nil
}

// Resume releases the approval gate in front of environment env.
func (s *PipelineRunService) Resume(ctx context.Context, runID, env string) error {
	exec, err := s.activeExecution(ctx, runID)
	if err != nil {
		return err
	}
	return s.engine.Resume(ctx, exec.WorkflowName, env)
}

// Stop ends a run at its current gate (rejection / approval expiry).
func (s *PipelineRunService) Stop(ctx context.Context, runID string) error {
	exec, err := s.activeExecution(ctx, runID)
	if err != nil {
		return err
	}
	return s.engine.Stop(ctx, exec.WorkflowName)
}

// Cancel terminates a run wherever it is.
func (s *PipelineRunService) Cancel(ctx context.Context, runID string) error {
	exec, err := s.activeExecution(ctx, runID)
	if err != nil {
		return err
	}
	return s.engine.Terminate(ctx, exec.WorkflowName)
}

// StageLogs returns a stage's full pod logs, if its pod still exists.
func (s *PipelineRunService) StageLogs(ctx context.Context, tenantID, runID, stage string) (string, error) {
	exec, err := s.repo.GetExecution(ctx, runID)
	if err != nil || exec == nil || (tenantID != "" && exec.TenantID != tenantID) {
		return "", ErrRunNotFound
	}
	if exec.WorkflowName == "" || s.engine == nil {
		return "", nil
	}
	wf, err := s.engine.Get(ctx, exec.WorkflowName)
	if err != nil {
		return "", fmt.Errorf("%w: workflow no longer available (logs are kept for 24h)", ErrRunNotFound)
	}
	for _, st := range mapWorkflow(wf, &exec.Spec).Stages {
		if st.Name == stage {
			if st.PodNode == nil {
				return "", nil
			}
			return s.engine.NodeLogs(ctx, exec.WorkflowName, *st.PodNode, 0)
		}
	}
	return "", ErrRunNotFound
}

// VerifyRunToken authenticates a deploy step's callback: the token must be
// this run's, and the run must still be in progress.
func (s *PipelineRunService) VerifyRunToken(ctx context.Context, runID, token string) error {
	exec, err := s.repo.GetExecution(ctx, runID)
	if err != nil || exec == nil || token == "" {
		return ErrRunUnauthorized
	}
	if subtle.ConstantTimeCompare([]byte(hashToken(token)), []byte(exec.RunTokenHash)) != 1 {
		return ErrRunUnauthorized
	}
	if domain.IsRunTerminal(exec.Status) {
		return ErrRunUnauthorized
	}
	return nil
}

// deployTarget loads the run and its environment at position pos.
func (s *PipelineRunService) deployTarget(ctx context.Context, runID string, pos int) (*domain.PipelineExecution, *domain.EnvironmentSpec, error) {
	exec, err := s.repo.GetExecution(ctx, runID)
	if err != nil || exec == nil {
		return nil, nil, ErrRunNotFound
	}
	env := exec.Spec.Environment(pos)
	if env == nil {
		return nil, nil, fmt.Errorf("%w: no environment at position %d", ErrRunNotFound, pos)
	}
	if s.deployer == nil && !env.IsGitops() {
		return nil, nil, fmt.Errorf("%w: kubeopera-api deploy integration", ErrNotConfigured)
	}
	return exec, env, nil
}

// DeployEnvironment points environment pos's app at this run's image.
func (s *PipelineRunService) DeployEnvironment(ctx context.Context, runID string, pos int) (image string, err error) {
	exec, env, err := s.deployTarget(ctx, runID, pos)
	if err != nil {
		return "", err
	}
	if exec.ImageDigest == "" {
		// The watcher records the digest as soon as the build node
		// finishes; read it straight from the Workflow if this callback
		// raced ahead of that.
		if wf, err := s.engine.Get(ctx, exec.WorkflowName); err == nil {
			exec.ImageDigest = mapWorkflow(wf, &exec.Spec).Digest
		}
	}
	if env.IsGitops() {
		return s.deployGitops(ctx, exec, pos, env)
	}
	image = exec.DeployImage()
	gen, err := s.deployer.SetAppImage(ctx, exec.TenantID, env.AppID, image, runID)
	if err != nil {
		return "", err
	}
	if exec.DeployGenerations == nil {
		exec.DeployGenerations = map[int]int64{}
	}
	exec.DeployGenerations[pos] = gen
	if err := s.repo.UpdateExecution(ctx, exec); err != nil {
		return "", fmt.Errorf("record deploy generation: %w", err)
	}
	slog.Info("pipeline deploy requested", "run_id", runID, "environment", env.Name, "app_id", env.AppID, "image", image, "generation", gen)
	return image, nil
}

// DeployStatus reports environment pos's rollout of this run's image.
func (s *PipelineRunService) DeployStatus(ctx context.Context, runID string, pos int) (*ports.AppRollout, error) {
	exec, env, err := s.deployTarget(ctx, runID, pos)
	if err != nil {
		return nil, err
	}
	if env.IsGitops() {
		return s.gitopsStatus(ctx, exec, pos, env)
	}
	gen, ok := exec.DeployGenerations[pos]
	if !ok {
		return nil, fmt.Errorf("%w: environment %s has not been deployed by this run", ErrInvalidRun, env.Name)
	}
	return s.deployer.Rollout(ctx, exec.TenantID, env.AppID, exec.DeployImage(), gen)
}

// Sync mirrors one Workflow's current state into cicd-gateway (called by
// the watcher on every change).
func (s *PipelineRunService) Sync(ctx context.Context, wf *ports.WorkflowSnapshot) {
	if wf.RunID == "" {
		return
	}
	exec, err := s.repo.GetExecution(ctx, wf.RunID)
	if err != nil || exec == nil {
		return // not one of ours (or a run from before this table existed)
	}
	if domain.IsRunTerminal(exec.Status) {
		// Already mirrored to completion -- the informer re-lists every
		// retained Workflow on restart and on resync.
		return
	}
	state := mapWorkflow(wf, &exec.Spec)

	changed := false
	if state.Digest != "" && exec.ImageDigest != state.Digest {
		exec.ImageDigest = state.Digest
		changed = true
	}
	if exec.WorkflowName == "" {
		exec.WorkflowName = wf.Name
		changed = true
	}
	terminal := domain.IsRunTerminal(state.Status)
	if exec.Status != state.Status {
		exec.Status = state.Status
		changed = true
		if terminal {
			now := time.Now().UTC()
			exec.FinishedAt = &now
		}
	}
	if changed {
		if err := s.repo.UpdateExecution(ctx, exec); err != nil {
			slog.Error("update execution", "run_id", exec.RunID, "error", err)
		}
	}

	report := cicdgateway.RunReport{
		Status:       state.Status,
		WorkflowName: wf.Name,
		ImageRef:     exec.ImageRef(),
		ImageDigest:  state.Digest,
		StatusReason: state.Reason,
		Stages:       s.stageReports(ctx, wf.Name, exec.RunID, state.Stages),
	}
	s.report(ctx, exec.RunID, report, terminal)

	if terminal && s.secrets != nil {
		if err := s.secrets.DeleteRunTokenSecret(ctx, exec.RunID); err != nil {
			slog.Error("delete run token secret", "run_id", exec.RunID, "error", err)
		}
	}
}

// stageReports converts stages to cicd-gateway reports, attaching a log
// excerpt to every failed stage and to the scan (its findings table is
// the useful part even on success).
func (s *PipelineRunService) stageReports(ctx context.Context, wfName, runID string, stages []stageState) []cicdgateway.StageReport {
	s.mu.Lock()
	cache := s.excerpts[runID]
	if cache == nil {
		cache = map[string]string{}
		s.excerpts[runID] = cache
	}
	s.mu.Unlock()

	out := make([]cicdgateway.StageReport, 0, len(stages))
	for _, st := range stages {
		r := cicdgateway.StageReport{
			Name: st.Name, Status: st.Status, StartedAt: st.StartedAt, FinishedAt: st.FinishedAt,
			ExitCode: st.ExitCode, Position: st.Position, Kind: st.Kind, Environment: st.Environment,
		}
		if st.Status == domain.RunFailed && st.Message != "" {
			msg := st.Message
			r.ErrorMessage = &msg
		}
		wantExcerpt := st.PodNode != nil && (st.Status == domain.RunFailed || (st.Kind == kindScan && st.Status == domain.RunSuccess))
		s.mu.Lock()
		excerpt, have := cache[st.Name]
		s.mu.Unlock()
		if wantExcerpt && !have && s.engine != nil {
			if logs, err := s.engine.NodeLogs(ctx, wfName, *st.PodNode, excerptLines); err == nil {
				excerpt, have = strings.TrimSpace(logs), true
				s.mu.Lock()
				cache[st.Name] = excerpt
				s.mu.Unlock()
			}
		}
		if have && excerpt != "" {
			e := excerpt
			r.LogExcerpt = &e
		}
		out = append(out, r)
	}
	return out
}

// report sends a run report unless it's identical to the last one sent for
// that run. Terminal reports are retried, and clear the run's caches once
// delivered.
func (s *PipelineRunService) report(ctx context.Context, runID string, r cicdgateway.RunReport, terminal bool) {
	if s.reporter == nil {
		return
	}
	fingerprint, _ := json.Marshal(r)
	s.mu.Lock()
	if s.lastReport[runID] == string(fingerprint) {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	attempts := 1
	if terminal {
		attempts = 5
	}
	var err error
	for i := 0; i < attempts; i++ {
		if err = s.reporter.ReportRun(ctx, runID, r); err == nil {
			break
		}
		time.Sleep(time.Duration(i+1) * time.Second)
	}
	if err != nil {
		slog.Error("report pipeline run", "run_id", runID, "status", r.Status, "error", err)
		return
	}

	s.mu.Lock()
	if terminal {
		delete(s.lastReport, runID)
		delete(s.excerpts, runID)
	} else {
		s.lastReport[runID] = string(fingerprint)
	}
	s.mu.Unlock()
}

// Watch mirrors every pipeline Workflow into cicd-gateway until ctx is done.
func (s *PipelineRunService) Watch(ctx context.Context) {
	if s.engine == nil {
		return
	}
	for {
		err := s.engine.Watch(ctx, func(wf *ports.WorkflowSnapshot) { s.Sync(ctx, wf) })
		if ctx.Err() != nil {
			return
		}
		slog.Error("workflow watch ended, restarting", "error", err)
		time.Sleep(5 * time.Second)
	}
}
