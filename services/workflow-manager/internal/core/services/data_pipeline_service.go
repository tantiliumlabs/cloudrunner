package services

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

// DataPipelineService owns tenants' data-engineering pipelines: every save
// renders and validates a WorkflowTemplate, stores it as a new immutable
// version and applies it to the tenant's data namespace; a schedule is a
// CronWorkflow pointing at the current version.
type DataPipelineService struct {
	repo       ports.PipelineRepository
	secrets    ports.SecretRepository
	namespaces *TenantNamespaceService
	plane      ports.DataPlane
	actions    ports.ActionRepository
	limits     Limits
	integ      PipelineIntegrations
	log        *slog.Logger
	// keepVersions is how many versions keep their WorkflowTemplate
	// applied (older ones are only history; a retry of a run that old
	// falls back to resubmitting from the current version).
	keepVersions int

	// ptype is the pipeline type this instance serves (domain.PipelineType*)
	// and resource the permission resource guarding it; mlEnv is what ML
	// pipelines' steps are given. See NewMLPipelineService.
	ptype    string
	resource string
	mlEnv    MLEnvironment
	tracking ports.Tracking // ML: experiments are created per pipeline
}

// PipelineIntegrations are the optional parts: event triggers (nil Events
// or a disabled config refuses triggers) and Git-sourced definitions.
type PipelineIntegrations struct {
	Events       ports.EventsPlane
	EventsConfig EventsConfig
	Git          ports.GitClient
}

func NewDataPipelineService(repo ports.PipelineRepository, secrets ports.SecretRepository, namespaces *TenantNamespaceService,
	plane ports.DataPlane, actions ports.ActionRepository, limits Limits, integ PipelineIntegrations, log *slog.Logger) *DataPipelineService {
	if integ.Events == nil {
		integ.EventsConfig = EventsConfig{}
	}
	return &DataPipelineService{repo: repo, secrets: secrets, namespaces: namespaces, plane: plane, actions: actions,
		limits: limits, integ: integ, log: log, keepVersions: 10,
		ptype: domain.PipelineTypeData, resource: domain.ResourceDataPipelines}
}

// NewMLPipelineService serves ML pipelines with the same machinery
// (versions, schedules, triggers, Git, notifications): the same stores and
// namespaces, its own type, permission resource and render rules.
func NewMLPipelineService(data *DataPipelineService, env MLEnvironment, tracking ports.Tracking) *DataPipelineService {
	ml := *data
	ml.ptype, ml.resource, ml.mlEnv, ml.tracking = domain.PipelineTypeML, domain.ResourceMLPipelines, env, tracking
	return &ml
}

// Type is the pipeline type this service serves.
func (s *DataPipelineService) Type() string { return s.ptype }

func (s *DataPipelineService) noun() string {
	if s.ptype == domain.PipelineTypeML {
		return "ML pipeline"
	}
	return "data pipeline"
}

func pipelineType(p *domain.DataPipeline) string {
	if p.Type == "" {
		return domain.PipelineTypeData
	}
	return p.Type
}

// PipelineInput is a create/update request. Definition is Spec (form mode)
// or YAML (yaml mode); the schedule fields live on the pipeline itself.
type PipelineInput struct {
	Name              string               `json:"name"`
	Description       string               `json:"description"`
	Mode              string               `json:"mode"`
	Spec              *domain.PipelineSpec `json:"spec,omitempty"`
	YAML              string               `json:"yaml,omitempty"`
	Schedule          string               `json:"schedule"`
	Timezone          string               `json:"timezone"`
	ConcurrencyPolicy string               `json:"concurrency_policy"`
	SchedulePaused    bool                 `json:"schedule_paused"`
	Comment           string               `json:"comment,omitempty"`

	Triggers      []domain.EventTrigger     `json:"triggers,omitempty"`
	Notifications []domain.NotificationRule `json:"notifications,omitempty"`
	// Source "git" takes the definition from Git (Spec/YAML are ignored
	// and refused on update); "" or "ui" is the wizard / YAML editor.
	Source string            `json:"source,omitempty"`
	Git    *domain.GitSource `json:"git,omitempty"`
}

// ValidationResult is what Validate (and a refused save) reports.
type ValidationResult struct {
	Valid  bool     `json:"valid"`
	Errors []string `json:"errors"`
	YAML   string   `json:"yaml,omitempty"`
}

// ValidationError carries every problem of a refused save.
type ValidationError struct{ Errors []string }

func (e *ValidationError) Error() string {
	return domain.ErrInvalid.Error() + ": " + strings.Join(e.Errors, "; ")
}
func (e *ValidationError) Unwrap() error { return domain.ErrInvalid }

// PipelineView is a pipeline with its current version.
type PipelineView struct {
	*domain.DataPipeline
	Current *domain.DataPipelineVersion `json:"current_version_detail,omitempty"`
}

const maxYAMLBytes = 256 << 10

var (
	cronFieldRe      = regexp.MustCompile(`^[0-9*/,\-A-Za-z?LW#]+$`)
	concurrencyModes = map[string]bool{"Allow": true, "Forbid": true, "Replace": true}
	secretNameRe     = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,40}[a-z0-9])?$`)
)

// Data-pipeline permission needs: "" for reads, otherwise the action on
// the data-pipelines resource the call requires.
const (
	needRead    = ""
	needWrite   = domain.ActionWrite
	needExecute = domain.ActionExecute
	needDelete  = domain.ActionDelete
)

func (s *DataPipelineService) require(scope domain.Scope, need string) error {
	if scope.TenantID == "" {
		return fmt.Errorf("%w: pipelines belong to a tenant -- sign in as a tenant user, or choose the tenant to act for", domain.ErrInvalid)
	}
	resource := s.resource
	if resource == "" {
		resource = domain.ResourceDataPipelines
	}
	if need != needRead && !scope.Can(resource, need) {
		return fmt.Errorf("%w: this needs the %s:%s permission", domain.ErrForbidden, resource, need)
	}
	return nil
}

// Validate dry-runs a save: render, allowlist check and argo lint, without
// provisioning or storing anything.
func (s *DataPipelineService) Validate(ctx context.Context, scope domain.Scope, in PipelineInput) (*ValidationResult, error) {
	if err := s.require(scope, needRead); err != nil {
		return nil, err
	}
	known, err := s.secretNames(ctx, scope.TenantID)
	if err != nil {
		return nil, err
	}
	name := in.Name
	if name == "" {
		name = "preview"
	}
	ns := domain.TenantNamespace(scope.TenantID)
	if in.Source == domain.SourceGit {
		if _, err := s.fetchGitDefinition(ctx, ns, &in); err != nil {
			return &ValidationResult{Valid: false, Errors: []string{err.Error()}}, nil
		}
	}
	obj, yml, errs := s.render(ns, scope.TenantID, "preview", name, 1, in, known)
	if len(errs) == 0 && obj != nil {
		keys, err := s.secretKeys(ctx, scope.TenantID)
		if err != nil {
			return nil, err
		}
		errs = append(errs, s.validateSettings(in, obj, keys)...)
	}
	if len(errs) == 0 && obj != nil {
		errs = append(errs, s.lint(ctx, ns, obj)...)
	}
	if errs == nil {
		errs = []string{}
	}
	return &ValidationResult{Valid: len(errs) == 0, Errors: errs, YAML: yml}, nil
}

// render builds, forces and validates one version's WorkflowTemplate.
func (s *DataPipelineService) render(ns, tenantID, pipelineID, name string, version int, in PipelineInput, secrets map[string]bool) (map[string]interface{}, string, []string) {
	var errs []string
	if err := ValidatePipelineName(name); err != nil {
		errs = append(errs, strings.TrimPrefix(err.Error(), domain.ErrInvalid.Error()+": "))
	}
	errs = append(errs, validateSchedule(in)...)
	if len(in.Description) > 1000 {
		errs = append(errs, "description is limited to 1000 characters")
	}

	ml := s.ptype == domain.PipelineTypeML
	var obj map[string]interface{}
	switch in.Mode {
	case domain.ModeForm, "":
		if in.Spec == nil {
			return nil, "", append(errs, "spec is required in form mode")
		}
		if !ml && in.Spec.ML != nil {
			return nil, "", append(errs, "model and deployment settings belong to ML pipelines")
		}
		if ml && in.Spec.ML == nil {
			return nil, "", append(errs, "an ML pipeline needs its model, gate and deployment settings")
		}
		if e := ValidateSpec(*in.Spec, secrets, s.limits); len(e) > 0 {
			return nil, "", append(errs, e...)
		}
		if ml {
			if e := ValidateMLSpec(*in.Spec, s.mlEnv); len(e) > 0 {
				return nil, "", append(errs, e...)
			}
		}
		obj = Compile(CompileInput{Namespace: ns, TenantID: tenantID, PipelineID: pipelineID, PipelineName: name, Version: version,
			Spec: *in.Spec, ML: s.mlEnv})
	case domain.ModeYAML:
		if ml {
			// The control stages must be the ones the stored spec implies,
			// so ML pipelines are defined in the form (or a Git MLPipeline
			// document) only; their YAML is read-only.
			return nil, "", append(errs, "ML pipelines are defined with the form or an MLPipeline document in Git, not raw YAML")
		}
		if len(in.YAML) > maxYAMLBytes {
			return nil, "", append(errs, "the YAML is larger than 256 KiB")
		}
		if err := yaml.Unmarshal([]byte(in.YAML), &obj); err != nil || obj == nil {
			return nil, "", append(errs, "the YAML doesn't parse as a single object")
		}
		obj = jsonRoundTrip(obj)
		if obj["kind"] != nil && obj["kind"] != "WorkflowTemplate" {
			return nil, "", append(errs, "kind must be WorkflowTemplate")
		}
	default:
		return nil, "", append(errs, "mode must be form or yaml")
	}

	ForceTemplate(obj, ns, TemplateName(name, version), PipelineLabels(tenantID, pipelineID, version))
	errs = append(errs, ValidateTemplate(obj, ValidateInput{Namespace: ns, Secrets: secrets, Limits: s.limits, ML: ml})...)
	out, err := yaml.Marshal(obj)
	if err != nil {
		errs = append(errs, "rendering YAML failed: "+err.Error())
	}
	return obj, string(out), errs
}

// jsonRoundTrip normalizes YAML-decoded values (float64 numbers etc.) to
// the types the dynamic client expects.
func jsonRoundTrip(in map[string]interface{}) map[string]interface{} {
	b, err := json.Marshal(in)
	if err != nil {
		return in
	}
	var out map[string]interface{}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return in
	}
	return convertNumbers(out).(map[string]interface{})
}

func convertNumbers(v interface{}) interface{} {
	switch t := v.(type) {
	case map[string]interface{}:
		for k, val := range t {
			t[k] = convertNumbers(val)
		}
		return t
	case []interface{}:
		for i, val := range t {
			t[i] = convertNumbers(val)
		}
		return t
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return i
		}
		f, _ := t.Float64()
		return f
	default:
		return v
	}
}

func validateSchedule(in PipelineInput) []string {
	var errs []string
	if in.Schedule != "" {
		fields := strings.Fields(in.Schedule)
		ok := len(fields) == 5
		for _, f := range fields {
			ok = ok && cronFieldRe.MatchString(f)
		}
		if !ok && !strings.HasPrefix(in.Schedule, "@") {
			errs = append(errs, "schedule must be a 5-field cron expression, e.g. \"0 2 * * *\"")
		}
	}
	if in.Timezone != "" {
		if _, err := time.LoadLocation(in.Timezone); err != nil {
			errs = append(errs, fmt.Sprintf("unknown timezone %q", in.Timezone))
		}
	}
	if in.ConcurrencyPolicy != "" && !concurrencyModes[in.ConcurrencyPolicy] {
		errs = append(errs, "concurrency policy must be Allow, Forbid or Replace")
	}
	return errs
}

func (s *DataPipelineService) lint(ctx context.Context, ns string, obj map[string]interface{}) []string {
	if s.plane == nil {
		return nil
	}
	err := s.plane.Lint(ctx, ns, obj)
	switch {
	case err == nil, errors.Is(err, domain.ErrNotConfigured), errors.Is(err, domain.ErrUnavailable):
		// Lint is a second opinion; the allowlist already ran. Don't block
		// saves on argo-server being briefly unreachable.
		if err != nil && !errors.Is(err, domain.ErrNotConfigured) {
			s.log.Warn("argo lint unavailable", "error", err)
		}
		return nil
	default:
		return []string{"argo lint: " + strings.TrimPrefix(err.Error(), domain.ErrInvalid.Error()+": ")}
	}
}

func (s *DataPipelineService) secretNames(ctx context.Context, tenantID string) (map[string]bool, error) {
	list, err := s.secrets.ListSecrets(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, sec := range list {
		out[sec.Name] = true
	}
	return out, nil
}

// secretKeys maps each tenant secret to its key names.
func (s *DataPipelineService) secretKeys(ctx context.Context, tenantID string) (map[string][]string, error) {
	list, err := s.secrets.ListSecrets(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, sec := range list {
		out[sec.Name] = sec.Keys
	}
	return out, nil
}

var gitRepoRe = regexp.MustCompile(`^[A-Za-z0-9_.\-]+(/[A-Za-z0-9_.\-]+)+$`)

// validateSettings checks the pipeline-level settings against the rendered
// template (whose arguments are the parameters triggers may set).
func (s *DataPipelineService) validateSettings(in PipelineInput, obj map[string]interface{}, secretKeys map[string][]string) []string {
	params := map[string]bool{}
	for name := range templateParams(obj) {
		params[name] = true
	}
	errs := ValidateTriggers(in.Triggers, params, secretKeys, s.integ.EventsConfig)

	if len(in.Notifications) > 10 {
		errs = append(errs, "at most 10 notification rules")
	}
	for i, n := range in.Notifications {
		where := fmt.Sprintf("notification %d", i+1)
		key := map[string]string{domain.NotifySlack: SlackWebhookKey, domain.NotifyPagerDuty: PagerDutyRoutingKey}[n.Type]
		if key == "" {
			errs = append(errs, where+": type must be slack or pagerduty")
			continue
		}
		if keys, ok := secretKeys[n.Secret]; !ok {
			errs = append(errs, fmt.Sprintf("%s: unknown secret %q", where, n.Secret))
		} else if !contains(keys, key) {
			errs = append(errs, fmt.Sprintf("%s: secret %q has no %s", where, n.Secret, key))
		}
		if len(n.On) == 0 {
			errs = append(errs, where+": choose when to notify (failed, succeeded)")
		}
		for _, on := range n.On {
			if on != "failed" && on != "succeeded" {
				errs = append(errs, where+": notify on failed and/or succeeded")
			}
		}
	}

	if in.Source == domain.SourceGit {
		errs = append(errs, validateGitSource(in.Git, secretKeys)...)
	} else if in.Source != "" && in.Source != domain.SourceUI {
		errs = append(errs, "source must be ui or git")
	}
	return errs
}

func validateGitSource(g *domain.GitSource, secretKeys map[string][]string) []string {
	if g == nil {
		return []string{"Git source settings are required"}
	}
	var errs []string
	if g.Provider != "github" && g.Provider != "gitlab" {
		errs = append(errs, "Git provider must be github or gitlab")
	}
	if !gitRepoRe.MatchString(g.Repository) {
		errs = append(errs, "repository must look like owner/repo")
	}
	if strings.TrimSpace(g.Branch) == "" || strings.ContainsAny(g.Branch, " \t\n") {
		errs = append(errs, "a branch is required")
	}
	if g.Path == "" || strings.HasPrefix(g.Path, "/") || strings.Contains(g.Path, "..") ||
		!(strings.HasSuffix(g.Path, ".yaml") || strings.HasSuffix(g.Path, ".yml")) {
		errs = append(errs, "path must be a relative .yaml file in the repository")
	}
	if g.Secret != "" {
		if keys, ok := secretKeys[g.Secret]; !ok || !contains(keys, "GIT_TOKEN") {
			errs = append(errs, fmt.Sprintf("Git secret %q needs a GIT_TOKEN key", g.Secret))
		}
	}
	return errs
}

// templateParams returns a WorkflowTemplate's declared parameters and their
// default values.
func templateParams(obj map[string]interface{}) map[string]string {
	out := map[string]string{}
	spec, _ := obj["spec"].(map[string]interface{})
	args, _ := spec["arguments"].(map[string]interface{})
	list, _ := args["parameters"].([]interface{})
	for _, raw := range list {
		p, _ := raw.(map[string]interface{})
		name, _ := p["name"].(string)
		if name == "" {
			continue
		}
		v, _ := p["value"].(string)
		out[name] = v
	}
	return out
}

func (s *DataPipelineService) Create(ctx context.Context, scope domain.Scope, in PipelineInput) (*PipelineView, error) {
	if err := s.require(scope, needWrite); err != nil {
		return nil, err
	}
	if in.Mode == "" {
		in.Mode = domain.ModeForm
	}
	if existing, err := s.repo.FindPipelineByName(ctx, scope.TenantID, in.Name); err != nil {
		return nil, err
	} else if existing != nil {
		return nil, fmt.Errorf("%w: a pipeline named %q already exists (data and ML pipeline names share one list)", domain.ErrConflict, in.Name)
	}
	known, err := s.secretNames(ctx, scope.TenantID)
	if err != nil {
		return nil, err
	}
	keys, err := s.secretKeys(ctx, scope.TenantID)
	if err != nil {
		return nil, err
	}
	ns := domain.TenantNamespace(scope.TenantID)
	var gitStatus *domain.GitSyncStatus
	if in.Source == domain.SourceGit {
		if errs := validateGitSource(in.Git, keys); len(errs) > 0 {
			return nil, &ValidationError{Errors: errs}
		}
		if gitStatus, err = s.fetchGitDefinition(ctx, ns, &in); err != nil {
			return nil, &ValidationError{Errors: []string{err.Error()}}
		}
	}
	// Validate before provisioning anything, so a bad first save doesn't
	// leave a namespace behind.
	if preview, _, errs := s.render(ns, scope.TenantID, "preview", in.Name, 1, in, known); len(errs) > 0 {
		return nil, &ValidationError{Errors: errs}
	} else if errs := s.validateSettings(in, preview, keys); len(errs) > 0 {
		return nil, &ValidationError{Errors: errs}
	}
	ns, err = s.namespaces.Ensure(ctx, scope.TenantID)
	if err != nil {
		return nil, err
	}

	p := &domain.DataPipeline{
		ID: newUUID(), TenantID: scope.TenantID, Name: in.Name, Description: in.Description, Mode: in.Mode, Type: s.ptype, Namespace: ns,
		CurrentVersion: 1, Schedule: strings.TrimSpace(in.Schedule), Timezone: in.Timezone,
		ConcurrencyPolicy: in.ConcurrencyPolicy, SchedulePaused: in.SchedulePaused, CreatedBy: scope.Email,
	}
	applySettings(p, in)
	p.GitStatus = gitStatus
	obj, yml, errs := s.render(ns, p.TenantID, p.ID, p.Name, 1, in, known)
	if len(errs) == 0 {
		errs = s.lint(ctx, ns, obj)
	}
	if len(errs) > 0 {
		return nil, &ValidationError{Errors: errs}
	}
	v := &domain.DataPipelineVersion{
		PipelineID: p.ID, Version: 1, Mode: in.Mode, Spec: in.Spec, RenderedYAML: yml,
		TemplateName: TemplateName(p.Name, 1), Comment: in.Comment, CreatedBy: scope.Email,
	}
	if in.Mode == domain.ModeYAML {
		v.Spec = nil
	}
	// Template before the row: a version must never point at a template
	// that was never applied.
	if err := s.plane.Apply(ctx, obj); err != nil {
		return nil, fmt.Errorf("%w: applying workflow template: %v", domain.ErrUnavailable, err)
	}
	if err := s.repo.CreatePipeline(ctx, p, v); err != nil {
		_ = s.deleteObjects(ctx, p)
		return nil, err
	}
	if err := s.finishVersion(ctx, p, v); err != nil {
		_ = s.deleteObjects(ctx, p)
		_ = s.repo.DeletePipeline(ctx, p.TenantID, p.ID)
		return nil, err
	}
	return &PipelineView{DataPipeline: p, Current: v}, nil
}

// applySettings copies the pipeline-level settings from a request.
func applySettings(p *domain.DataPipeline, in PipelineInput) {
	p.Description, p.Schedule, p.Timezone = in.Description, strings.TrimSpace(in.Schedule), in.Timezone
	p.ConcurrencyPolicy, p.SchedulePaused = in.ConcurrencyPolicy, in.SchedulePaused
	if p.ConcurrencyPolicy == "" {
		p.ConcurrencyPolicy = "Forbid"
	}
	p.Triggers, p.Notifications = in.Triggers, in.Notifications
	if p.Triggers == nil {
		p.Triggers = []domain.EventTrigger{}
	}
	if p.Notifications == nil {
		p.Notifications = []domain.NotificationRule{}
	}
	p.Source, p.Git = domain.SourceUI, nil
	if in.Source == domain.SourceGit {
		p.Source, p.Git = domain.SourceGit, in.Git
	}
	if p.Source != domain.SourceGit {
		p.GitStatus = nil
	}
}

// finishVersion points the schedule and the event triggers at the current
// version's template (or removes them), then garbage-collects templates of
// old versions.
func (s *DataPipelineService) finishVersion(ctx context.Context, p *domain.DataPipeline, v *domain.DataPipelineVersion) error {
	if err := s.applySchedule(ctx, p, v.TemplateName); err != nil {
		return err
	}
	if err := s.applyEvents(ctx, p, v); err != nil {
		return err
	}
	if s.tracking != nil && v.Spec != nil && v.Spec.ML != nil && v.Spec.ML.Tracking.MLflow {
		// Pre-create the experiment and give it to the tenant's MLflow
		// account, so no one else can claim the name first.
		if _, err := s.tracking.EnsureExperiment(ctx, ExperimentName(p), MLflowUser(p.Namespace)); err != nil {
			s.log.Warn("creating the MLflow experiment failed; steps will create it on first use", "pipeline", p.ID, "error", err)
		}
	}
	keep := map[string]bool{}
	for v := p.CurrentVersion; v > 0 && v > p.CurrentVersion-s.keepVersions; v-- {
		keep[TemplateName(p.Name, v)] = true
	}
	if err := s.plane.DeleteTemplates(ctx, p.Namespace, p.ID, keep); err != nil {
		s.log.Warn("garbage-collecting old workflow templates failed", "pipeline", p.ID, "error", err)
	}
	return nil
}

// applyEvents (re)applies the pipeline's Argo Events objects, or removes
// them when it has no triggers.
func (s *DataPipelineService) applyEvents(ctx context.Context, p *domain.DataPipeline, v *domain.DataPipelineVersion) error {
	if s.integ.Events == nil || !s.integ.EventsConfig.Enabled() {
		if len(p.Triggers) > 0 {
			return fmt.Errorf("%w: event triggers aren't enabled on this installation", domain.ErrNotConfigured)
		}
		return nil
	}
	in := EventsInput{Pipeline: p, TemplateName: v.TemplateName, Version: v.Version, Defaults: paramDefaults(v),
		Secrets: map[string]map[string][]byte{}}
	webhook := false
	for _, t := range p.Triggers {
		var secret string
		switch t.Type {
		case domain.TriggerSQS:
			secret = t.SQS.Secret
		case domain.TriggerKafka:
			secret = t.Kafka.Secret
		case domain.TriggerWebhook:
			webhook = true
		}
		if secret == "" || in.Secrets[secret] != nil {
			continue
		}
		data, ok, err := s.plane.ReadSecret(ctx, p.Namespace, domain.SecretObjectName(secret))
		if err != nil {
			return fmt.Errorf("%w: reading secret %s: %v", domain.ErrUnavailable, secret, err)
		}
		if !ok {
			return fmt.Errorf("%w: secret %s no longer exists", domain.ErrInvalid, secret)
		}
		in.Secrets[secret] = data
	}
	if webhook {
		token, err := s.webhookToken(ctx, p)
		if err != nil {
			return err
		}
		in.WebhookToken = token
	}
	if err := s.integ.Events.ApplyEventObjects(ctx, p.ID, CompileEvents(s.integ.EventsConfig, in)); err != nil {
		return fmt.Errorf("%w: applying event triggers: %v", domain.ErrUnavailable, err)
	}
	return nil
}

// webhookToken is the pipeline's webhook bearer token: kept across applies
// (callers configured it), minted on first use.
func (s *DataPipelineService) webhookToken(ctx context.Context, p *domain.DataPipeline) (string, error) {
	data, ok, err := s.integ.Events.ReadEventSecret(ctx, EventObjectsBase(p.ID)+"-webhook")
	if err != nil {
		return "", fmt.Errorf("%w: reading webhook token: %v", domain.ErrUnavailable, err)
	}
	if ok && len(data["token"]) > 0 {
		return string(data["token"]), nil
	}
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", b), nil
}

// WebhookInfo is a webhook trigger's URL and bearer token (tenant admins).
type WebhookInfo struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

func (s *DataPipelineService) WebhookInfo(ctx context.Context, scope domain.Scope, id, trigger string) (*WebhookInfo, error) {
	if err := s.require(scope, needWrite); err != nil {
		return nil, err
	}
	p, _, err := s.load(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	found := false
	for _, t := range p.Triggers {
		found = found || (t.Name == trigger && t.Type == domain.TriggerWebhook)
	}
	if !found || s.integ.Events == nil {
		return nil, fmt.Errorf("%w: webhook trigger %q", domain.ErrNotFound, trigger)
	}
	data, ok, err := s.integ.Events.ReadEventSecret(ctx, EventObjectsBase(p.ID)+"-webhook")
	if err != nil {
		return nil, fmt.Errorf("%w: %v", domain.ErrUnavailable, err)
	}
	if !ok {
		return nil, fmt.Errorf("%w: the webhook isn't provisioned yet", domain.ErrConflict)
	}
	return &WebhookInfo{URL: WebhookURL(s.integ.EventsConfig, p.ID, trigger), Token: string(data["token"])}, nil
}

func (s *DataPipelineService) applySchedule(ctx context.Context, p *domain.DataPipeline, templateName string) error {
	if p.Schedule == "" {
		if err := s.plane.Delete(ctx, "CronWorkflow", p.Namespace, CronName(p.Name)); err != nil && !errors.Is(err, domain.ErrNotFound) {
			return fmt.Errorf("%w: removing schedule: %v", domain.ErrUnavailable, err)
		}
		return nil
	}
	if err := s.plane.Apply(ctx, CompileCron(p, templateName)); err != nil {
		return fmt.Errorf("%w: applying schedule: %v", domain.ErrUnavailable, err)
	}
	return nil
}

// Update saves pipeline settings and, when the definition changed, a new
// version. PUT semantics: the request is the whole pipeline.
func (s *DataPipelineService) Update(ctx context.Context, scope domain.Scope, id string, in PipelineInput) (*PipelineView, error) {
	if err := s.require(scope, needWrite); err != nil {
		return nil, err
	}
	p, cur, err := s.load(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	if in.Name != "" && in.Name != p.Name {
		return nil, fmt.Errorf("%w: a pipeline can't be renamed", domain.ErrInvalid)
	}
	in.Name = p.Name
	if in.Mode == "" {
		in.Mode = p.Mode
	}
	if in.Source == "" {
		in.Source = p.Source
	}
	if in.Source == domain.SourceGit {
		if p.Source == domain.SourceGit && (in.Spec != nil || in.YAML != "") && definitionChanged(cur, in) {
			return nil, fmt.Errorf("%w: this pipeline's definition is managed in Git -- push a commit, or switch it back to the editor", domain.ErrConflict)
		}
		if in.Git == nil {
			in.Git = p.Git
		}
		// A new Git location (or switching to Git) takes the definition
		// from there now; otherwise the current one stands until the next
		// sync sees a new commit.
		if p.Source != domain.SourceGit || !sameGitSource(p.Git, in.Git) {
			keys, err := s.secretKeys(ctx, p.TenantID)
			if err != nil {
				return nil, err
			}
			if errs := validateGitSource(in.Git, keys); len(errs) > 0 {
				return nil, &ValidationError{Errors: errs}
			}
			status, err := s.fetchGitDefinition(ctx, p.Namespace, &in)
			if err != nil {
				return nil, &ValidationError{Errors: []string{err.Error()}}
			}
			p.GitStatus = status
			return s.saveVersion(ctx, scope, p, cur, in, definitionChanged(cur, in))
		}
		in.Mode, in.Spec, in.YAML = cur.Mode, cur.Spec, cur.RenderedYAML
		return s.saveVersion(ctx, scope, p, cur, in, false)
	}
	if in.Spec == nil && in.YAML == "" {
		// Settings-only update: keep the current definition.
		in.Mode, in.Spec, in.YAML = cur.Mode, cur.Spec, cur.RenderedYAML
	}
	return s.saveVersion(ctx, scope, p, cur, in, definitionChanged(cur, in))
}

func sameGitSource(a, b *domain.GitSource) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func definitionChanged(cur *domain.DataPipelineVersion, in PipelineInput) bool {
	if cur.Mode != in.Mode {
		return true
	}
	if in.Mode == domain.ModeYAML {
		return strings.TrimSpace(cur.RenderedYAML) != strings.TrimSpace(in.YAML)
	}
	a, _ := json.Marshal(cur.Spec)
	b, _ := json.Marshal(in.Spec)
	return string(a) != string(b)
}

func (s *DataPipelineService) saveVersion(ctx context.Context, scope domain.Scope, p *domain.DataPipeline, cur *domain.DataPipelineVersion, in PipelineInput, newVersion bool) (*PipelineView, error) {
	known, err := s.secretNames(ctx, p.TenantID)
	if err != nil {
		return nil, err
	}
	version := p.CurrentVersion
	if newVersion {
		version++
	}
	obj, yml, errs := s.render(p.Namespace, p.TenantID, p.ID, p.Name, version, in, known)
	if len(errs) == 0 {
		keys, err := s.secretKeys(ctx, p.TenantID)
		if err != nil {
			return nil, err
		}
		errs = s.validateSettings(in, obj, keys)
	}
	if len(errs) == 0 && newVersion {
		errs = s.lint(ctx, p.Namespace, obj)
	}
	if len(errs) > 0 {
		return nil, &ValidationError{Errors: errs}
	}

	gitStatus := p.GitStatus
	applySettings(p, in)
	if p.Source == domain.SourceGit {
		p.GitStatus = gitStatus
	}
	var v *domain.DataPipelineVersion
	if newVersion {
		v = &domain.DataPipelineVersion{
			PipelineID: p.ID, Version: version, Mode: in.Mode, Spec: in.Spec, RenderedYAML: yml,
			TemplateName: TemplateName(p.Name, version), Comment: in.Comment, CreatedBy: scope.Email,
		}
		if in.Mode == domain.ModeYAML {
			v.Spec = nil
		}
		// Template first: a version row must never point at a template
		// that was never applied.
		if err := s.plane.Apply(ctx, obj); err != nil {
			return nil, fmt.Errorf("%w: applying workflow template: %v", domain.ErrUnavailable, err)
		}
		p.Mode, p.CurrentVersion = in.Mode, version
	}
	if err := s.repo.UpdatePipeline(ctx, p, v); err != nil {
		return nil, err
	}
	current := cur
	if v != nil {
		current = v
	}
	if err := s.finishVersion(ctx, p, current); err != nil {
		return nil, err
	}
	return &PipelineView{DataPipeline: p, Current: current}, nil
}

// Rollback makes an old version current again -- as a new version, so the
// history stays append-only.
func (s *DataPipelineService) Rollback(ctx context.Context, scope domain.Scope, id string, version int) (*PipelineView, error) {
	if err := s.require(scope, needWrite); err != nil {
		return nil, err
	}
	p, cur, err := s.load(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	old, err := s.repo.GetVersion(ctx, p.ID, version)
	if err != nil {
		return nil, err
	}
	if old == nil {
		return nil, fmt.Errorf("%w: version %d", domain.ErrNotFound, version)
	}
	if p.Source == domain.SourceGit {
		return nil, fmt.Errorf("%w: this pipeline's definition is managed in Git -- revert the commit there", domain.ErrConflict)
	}
	in := settingsInput(p)
	in.Mode, in.Spec, in.YAML = old.Mode, old.Spec, old.RenderedYAML
	in.Comment = fmt.Sprintf("Rollback to version %d", version)
	if old.Mode == domain.ModeForm {
		in.YAML = ""
	}
	return s.saveVersion(ctx, scope, p, cur, in, true)
}

// settingsInput is a request that keeps all of a pipeline's settings.
func settingsInput(p *domain.DataPipeline) PipelineInput {
	return PipelineInput{
		Name: p.Name, Description: p.Description, Mode: p.Mode,
		Schedule: p.Schedule, Timezone: p.Timezone, ConcurrencyPolicy: p.ConcurrencyPolicy, SchedulePaused: p.SchedulePaused,
		Triggers: p.Triggers, Notifications: p.Notifications, Source: p.Source, Git: p.Git,
	}
}

func (s *DataPipelineService) load(ctx context.Context, scope domain.Scope, id string) (*domain.DataPipeline, *domain.DataPipelineVersion, error) {
	tenant := scope.TenantID
	if scope.Admin {
		tenant = "" // admins read any tenant's pipelines
	}
	p, err := s.repo.GetPipeline(ctx, tenant, id)
	if err != nil {
		return nil, nil, err
	}
	if p == nil || pipelineType(p) != s.ptype {
		return nil, nil, fmt.Errorf("%w: %s %s", domain.ErrNotFound, s.noun(), id)
	}
	cur, err := s.repo.GetVersion(ctx, p.ID, p.CurrentVersion)
	if err != nil {
		return nil, nil, err
	}
	if cur == nil {
		return nil, nil, fmt.Errorf("%w: data pipeline %s has no current version", domain.ErrConflict, id)
	}
	return p, cur, nil
}

func (s *DataPipelineService) Get(ctx context.Context, scope domain.Scope, id string) (*PipelineView, error) {
	if !scope.Admin {
		if err := s.require(scope, needRead); err != nil {
			return nil, err
		}
	}
	p, cur, err := s.load(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	return &PipelineView{DataPipeline: p, Current: cur}, nil
}

func (s *DataPipelineService) List(ctx context.Context, scope domain.Scope) ([]domain.DataPipeline, error) {
	if !scope.Admin {
		if err := s.require(scope, needRead); err != nil {
			return nil, err
		}
	}
	all, err := s.repo.ListPipelines(ctx, scope.TenantID)
	list := []domain.DataPipeline{}
	for _, p := range all {
		if pipelineType(&p) == s.ptype {
			list = append(list, p)
		}
	}
	return list, err
}

func (s *DataPipelineService) Versions(ctx context.Context, scope domain.Scope, id string) ([]domain.DataPipelineVersion, error) {
	p, _, err := s.load(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	return s.repo.ListVersions(ctx, p.ID)
}

func (s *DataPipelineService) Delete(ctx context.Context, scope domain.Scope, id string) error {
	if err := s.require(scope, needDelete); err != nil {
		return err
	}
	p, _, err := s.load(ctx, scope, id)
	if err != nil {
		return err
	}
	if err := s.deleteObjects(ctx, p); err != nil {
		return err
	}
	return s.repo.DeletePipeline(ctx, p.TenantID, p.ID)
}

func (s *DataPipelineService) deleteObjects(ctx context.Context, p *domain.DataPipeline) error {
	if err := s.plane.Delete(ctx, "CronWorkflow", p.Namespace, CronName(p.Name)); err != nil && !errors.Is(err, domain.ErrNotFound) {
		return fmt.Errorf("%w: removing schedule: %v", domain.ErrUnavailable, err)
	}
	if err := s.plane.DeleteTemplates(ctx, p.Namespace, p.ID, nil); err != nil {
		return fmt.Errorf("%w: removing workflow templates: %v", domain.ErrUnavailable, err)
	}
	if s.integ.Events != nil {
		if err := s.integ.Events.DeleteEventObjects(ctx, p.ID); err != nil {
			return fmt.Errorf("%w: removing event triggers: %v", domain.ErrUnavailable, err)
		}
	}
	return nil
}

// RunResult identifies the Workflow a run started.
type RunResult struct {
	ClusterID string `json:"cluster_id"`
	Namespace string `json:"namespace"`
	Workflow  string `json:"workflow"`
	Version   int    `json:"version"`
}

// Run submits the current version with parameter overrides. Only declared
// parameters may be set.
func (s *DataPipelineService) Run(ctx context.Context, scope domain.Scope, hostClusterID, id string, params map[string]string) (*RunResult, error) {
	if err := s.require(scope, needExecute); err != nil {
		return nil, err
	}
	p, cur, err := s.load(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	if err := validateParams(params); err != nil {
		return nil, err
	}
	declared := paramDefaults(cur)
	for k := range params {
		if _, ok := declared[k]; !ok {
			return nil, fmt.Errorf("%w: %q isn't a parameter of this pipeline", domain.ErrInvalid, k)
		}
	}
	wf := BuildRunWorkflow(p, cur.Version, cur.TemplateName, "manual", params)
	name, err := s.plane.Submit(ctx, wf)
	a := &domain.WorkflowAction{ClusterID: hostClusterID, Namespace: p.Namespace, Name: name, Action: domain.ActionRun,
		TenantID: scope.TenantID, ActorUserID: scope.UserID, ActorEmail: scope.Email, Result: "ok", Detail: p.Name}
	if err != nil {
		a.Result, a.Detail, a.Name = "error", truncate(err.Error(), 500), cur.TemplateName
	}
	if aerr := s.actions.CreateAction(ctx, a); aerr != nil {
		s.log.Warn("recording run action failed", "pipeline", p.ID, "error", aerr)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: submitting run: %v", domain.ErrUnavailable, err)
	}
	return &RunResult{ClusterID: hostClusterID, Namespace: p.Namespace, Workflow: name, Version: cur.Version}, nil
}

// paramDefaults is a version's declared parameters with their defaults,
// read from the template it applied (form and YAML alike).
func paramDefaults(v *domain.DataPipelineVersion) map[string]string {
	var obj map[string]interface{}
	if err := yaml.Unmarshal([]byte(v.RenderedYAML), &obj); err != nil {
		return map[string]string{}
	}
	return templateParams(obj)
}

func (s *DataPipelineService) SetSchedulePaused(ctx context.Context, scope domain.Scope, id string, paused bool) (*domain.DataPipeline, error) {
	if err := s.require(scope, needWrite); err != nil {
		return nil, err
	}
	p, _, err := s.load(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	if p.Schedule == "" {
		return nil, fmt.Errorf("%w: this pipeline has no schedule", domain.ErrConflict)
	}
	if err := s.plane.SetCronSuspended(ctx, p.Namespace, CronName(p.Name), paused); err != nil {
		return nil, fmt.Errorf("%w: updating schedule: %v", domain.ErrUnavailable, err)
	}
	p.SchedulePaused = paused
	if err := s.repo.UpdatePipeline(ctx, p, nil); err != nil {
		return nil, err
	}
	return p, nil
}

// ---- data secrets --------------------------------------------------------

// requireSecrets: the tenant's secrets serve data and ML pipelines alike,
// so either kind of pipeline-write permission may manage them.
func requireSecrets(scope domain.Scope) error {
	if scope.TenantID == "" {
		return fmt.Errorf("%w: secrets belong to a tenant -- sign in as a tenant user, or choose the tenant to act for", domain.ErrInvalid)
	}
	if !scope.Can(domain.ResourceDataPipelines, domain.ActionWrite) && !scope.Can(domain.ResourceMLPipelines, domain.ActionWrite) {
		return fmt.Errorf("%w: this needs the data-pipelines:write or ml-pipelines:write permission", domain.ErrForbidden)
	}
	return nil
}

func (s *DataPipelineService) ListSecrets(ctx context.Context, scope domain.Scope) ([]domain.DataSecret, error) {
	if err := s.require(scope, needRead); err != nil {
		return nil, err
	}
	list, err := s.secrets.ListSecrets(ctx, scope.TenantID)
	if list == nil {
		list = []domain.DataSecret{}
	}
	return list, err
}

// PutSecret creates or replaces a tenant secret. Values are write-only:
// they go to the Kubernetes Secret and are never stored or returned here.
func (s *DataPipelineService) PutSecret(ctx context.Context, scope domain.Scope, name string, data map[string]string) (*domain.DataSecret, error) {
	if err := requireSecrets(scope); err != nil {
		return nil, err
	}
	if !secretNameRe.MatchString(name) {
		return nil, fmt.Errorf("%w: secret names are 1-42 lowercase letters, digits or '-'", domain.ErrInvalid)
	}
	if len(data) == 0 || len(data) > 30 {
		return nil, fmt.Errorf("%w: a secret needs 1-30 keys", domain.ErrInvalid)
	}
	total := 0
	keys := make([]string, 0, len(data))
	bytes := map[string][]byte{}
	for k, v := range data {
		if !envNameRe.MatchString(k) {
			return nil, fmt.Errorf("%w: secret keys become environment variables, so %q isn't valid", domain.ErrInvalid, k)
		}
		total += len(v)
		keys = append(keys, k)
		bytes[k] = []byte(v)
	}
	if total > 64<<10 {
		return nil, fmt.Errorf("%w: secret values are limited to 64 KiB in total", domain.ErrInvalid)
	}
	sort.Strings(keys)
	ns, err := s.namespaces.Ensure(ctx, scope.TenantID)
	if err != nil {
		return nil, err
	}
	labels := map[string]string{LabelManagedBy: ManagedByValue, LabelTenantID: scope.TenantID, "kubeopera.io/data-secret": name}
	if err := s.plane.UpsertSecret(ctx, ns, domain.SecretObjectName(name), labels, bytes); err != nil {
		return nil, fmt.Errorf("%w: writing secret: %v", domain.ErrUnavailable, err)
	}
	rec := &domain.DataSecret{TenantID: scope.TenantID, Name: name, Keys: keys, CreatedBy: scope.Email}
	if err := s.secrets.UpsertSecret(ctx, rec); err != nil {
		return nil, err
	}
	return rec, nil
}

// DeleteSecret refuses while a pipeline's current version still uses it.
func (s *DataPipelineService) DeleteSecret(ctx context.Context, scope domain.Scope, name string) error {
	if err := requireSecrets(scope); err != nil {
		return err
	}
	pipelines, err := s.repo.ListPipelines(ctx, scope.TenantID)
	if err != nil {
		return err
	}
	ref := domain.SecretObjectName(name)
	for _, p := range pipelines {
		v, err := s.repo.GetVersion(ctx, p.ID, p.CurrentVersion)
		if err != nil {
			return err
		}
		if v != nil && strings.Contains(v.RenderedYAML, ref) {
			return fmt.Errorf("%w: secret %q is used by pipeline %q", domain.ErrConflict, name, p.Name)
		}
	}
	ns := domain.TenantNamespace(scope.TenantID)
	if err := s.plane.DeleteSecret(ctx, ns, ref); err != nil && !errors.Is(err, domain.ErrNotFound) {
		return fmt.Errorf("%w: deleting secret: %v", domain.ErrUnavailable, err)
	}
	return s.secrets.DeleteSecret(ctx, scope.TenantID, name)
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// randomToken is n random bytes, hex-encoded.
func randomToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%x", b)
}
