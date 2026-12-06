package services

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

// ---- fakes ------------------------------------------------------------------------

type memPipelines struct {
	mu       sync.Mutex
	p        map[string]*domain.DataPipeline
	versions map[string][]domain.DataPipelineVersion
}

func newMemPipelines() *memPipelines {
	return &memPipelines{p: map[string]*domain.DataPipeline{}, versions: map[string][]domain.DataPipelineVersion{}}
}
func clonePipeline(p *domain.DataPipeline) *domain.DataPipeline { c := *p; return &c }
func (m *memPipelines) CreatePipeline(_ context.Context, p *domain.DataPipeline, v *domain.DataPipelineVersion) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.p[p.ID] = clonePipeline(p)
	v.PipelineID = p.ID
	m.versions[p.ID] = append(m.versions[p.ID], *v)
	return nil
}
func (m *memPipelines) UpdatePipeline(_ context.Context, p *domain.DataPipeline, v *domain.DataPipelineVersion) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.p[p.ID] = clonePipeline(p)
	if v != nil {
		m.versions[p.ID] = append(m.versions[p.ID], *v)
	}
	return nil
}
func (m *memPipelines) GetPipeline(_ context.Context, tenant, id string) (*domain.DataPipeline, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.p[id]
	if p == nil || (tenant != "" && p.TenantID != tenant) {
		return nil, nil
	}
	return clonePipeline(p), nil
}
func (m *memPipelines) FindPipelineByName(_ context.Context, tenant, name string) (*domain.DataPipeline, error) {
	for _, p := range m.p {
		if p.TenantID == tenant && p.Name == name {
			return clonePipeline(p), nil
		}
	}
	return nil, nil
}
func (m *memPipelines) ListPipelines(_ context.Context, tenant string) ([]domain.DataPipeline, error) {
	var out []domain.DataPipeline
	for _, p := range m.p {
		if tenant == "" || p.TenantID == tenant {
			out = append(out, *p)
		}
	}
	return out, nil
}
func (m *memPipelines) DeletePipeline(_ context.Context, _, id string) error {
	delete(m.p, id)
	return nil
}
func (m *memPipelines) ListVersions(_ context.Context, id string) ([]domain.DataPipelineVersion, error) {
	return m.versions[id], nil
}
func (m *memPipelines) GetVersion(_ context.Context, id string, v int) (*domain.DataPipelineVersion, error) {
	for _, x := range m.versions[id] {
		if x.Version == v {
			c := x
			return &c, nil
		}
	}
	return nil, nil
}
func (m *memPipelines) ListGitPipelines(context.Context) ([]domain.DataPipeline, error) {
	var out []domain.DataPipeline
	for _, p := range m.p {
		if p.Source == domain.SourceGit {
			out = append(out, *p)
		}
	}
	return out, nil
}
func (m *memPipelines) SetGitStatus(_ context.Context, id string, st *domain.GitSyncStatus) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p := m.p[id]; p != nil {
		p.GitStatus = st
	}
	return nil
}

type memSecrets struct{ list []domain.DataSecret }

func (m *memSecrets) ListSecrets(context.Context, string) ([]domain.DataSecret, error) {
	return m.list, nil
}
func (m *memSecrets) UpsertSecret(_ context.Context, s *domain.DataSecret) error {
	m.list = append(m.list, *s)
	return nil
}
func (m *memSecrets) DeleteSecret(context.Context, string, string) error { return nil }

type memNamespaces struct {
	ns map[string]*domain.TenantDataNamespace
}

func (m *memNamespaces) GetTenantNamespace(_ context.Context, t string) (*domain.TenantDataNamespace, error) {
	return m.ns[t], nil
}
func (m *memNamespaces) UpsertTenantNamespace(_ context.Context, n *domain.TenantDataNamespace) error {
	m.ns[n.TenantID] = n
	return nil
}

type fakePlane struct {
	applied   map[string]map[string]interface{}
	secrets   map[string]map[string][]byte
	submitted []map[string]interface{}
}

func newFakePlane() *fakePlane {
	return &fakePlane{applied: map[string]map[string]interface{}{}, secrets: map[string]map[string][]byte{}}
}
func (f *fakePlane) EnsureNamespace(context.Context, ports.NamespaceSpec) error { return nil }
func (f *fakePlane) ReadSecret(_ context.Context, ns, name string) (map[string][]byte, bool, error) {
	d, ok := f.secrets[ns+"/"+name]
	return d, ok, nil
}
func (f *fakePlane) UpsertSecret(_ context.Context, ns, name string, _ map[string]string, data map[string][]byte) error {
	f.secrets[ns+"/"+name] = data
	return nil
}
func (f *fakePlane) DeleteSecret(context.Context, string, string) error { return nil }
func (f *fakePlane) Apply(_ context.Context, obj map[string]interface{}) error {
	_ = runtime.DeepCopyJSON(obj)
	md := obj["metadata"].(map[string]interface{})
	f.applied[obj["kind"].(string)+"/"+md["name"].(string)] = obj
	return nil
}
func (f *fakePlane) Delete(_ context.Context, kind, _, name string) error {
	delete(f.applied, kind+"/"+name)
	return nil
}
func (f *fakePlane) DeleteTemplates(context.Context, string, string, map[string]bool) error {
	return nil
}
func (f *fakePlane) SetCronSuspended(context.Context, string, string, bool) error { return nil }
func (f *fakePlane) Submit(_ context.Context, obj map[string]interface{}) (string, error) {
	f.submitted = append(f.submitted, obj)
	return "dp-run-1", nil
}
func (f *fakePlane) Lint(context.Context, string, map[string]interface{}) error {
	return domain.ErrNotConfigured
}

type fakeStore struct{}

func (fakeStore) EnsureTenantCredentials(context.Context, string, string, string, *ports.ArtifactCredentials) (ports.ArtifactCredentials, error) {
	return ports.ArtifactCredentials{AccessKey: "AKIA", SecretKey: "s"}, nil
}
func (fakeStore) Open(context.Context, string) (io.ReadCloser, int64, error) {
	return nil, 0, errors.New("no")
}
func (fakeStore) Bucket() string                                      { return "b" }
func (fakeStore) Region() string                                      { return "eu-north-1" }
func (fakeStore) Endpoint() string                                    { return "s3.amazonaws.com" }
func (fakeStore) Insecure() bool                                      { return false }
func (fakeStore) Stat(context.Context, string) (bool, int64, error)   { return false, 0, nil }
func (fakeStore) List(context.Context, string, int) ([]string, error) { return nil, nil }
func (fakeStore) Copy(context.Context, string, string) error          { return nil }
func (fakeStore) Put(context.Context, string, string, []byte) error   { return nil }

type fakeEvents struct {
	objs    map[string][]map[string]interface{}
	secrets map[string]map[string][]byte
}

func (f *fakeEvents) ApplyEventObjects(_ context.Context, id string, objs []map[string]interface{}) error {
	for _, o := range objs {
		_ = runtime.DeepCopyJSON(o)
	}
	f.objs[id] = objs
	return nil
}
func (f *fakeEvents) DeleteEventObjects(_ context.Context, id string) error {
	delete(f.objs, id)
	return nil
}
func (f *fakeEvents) ReadEventSecret(_ context.Context, name string) (map[string][]byte, bool, error) {
	d, ok := f.secrets[name]
	return d, ok, nil
}

type fakeGit struct {
	commit ports.GitCommit
	files  map[string]string // sha -> content
}

func (f *fakeGit) LatestCommit(context.Context, domain.GitSource, string) (ports.GitCommit, error) {
	return f.commit, nil
}
func (f *fakeGit) ReadFile(_ context.Context, _ domain.GitSource, _ string, ref string) ([]byte, error) {
	c, ok := f.files[ref]
	if !ok {
		return nil, fmt.Errorf("no file at %s", ref)
	}
	return []byte(c), nil
}

type pipelineFixture struct {
	svc    *DataPipelineService
	repo   *memPipelines
	plane  *fakePlane
	events *fakeEvents
	git    *fakeGit
}

var eventsTestConfig = EventsConfig{Namespace: "kubeopera-pipeline-events", SensorAccount: "pipeline-sensor",
	PublicHost: "events.example.com", TLSSecret: "pipeline-events-tls", IngressClass: "nginx"}

func newPipelineFixture() *pipelineFixture {
	f := &pipelineFixture{repo: newMemPipelines(), plane: newFakePlane(),
		events: &fakeEvents{objs: map[string][]map[string]interface{}{}, secrets: map[string]map[string][]byte{}},
		git:    &fakeGit{files: map[string]string{}}}
	secrets := &memSecrets{list: []domain.DataSecret{
		{Name: "aws-events", Keys: []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}},
		{Name: "slack", Keys: []string{SlackWebhookKey}},
		{Name: "git", Keys: []string{"GIT_TOKEN"}},
	}}
	ns := NewTenantNamespaceService(f.plane, fakeStore{}, &memNamespaces{ns: map[string]*domain.TenantDataNamespace{}}, NamespaceConfig{})
	f.svc = NewDataPipelineService(f.repo, secrets, ns, f.plane, &memActions{}, testLimits,
		PipelineIntegrations{Events: f.events, EventsConfig: eventsTestConfig, Git: f.git}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	tenantNS := domain.TenantNamespace("tenant-a")
	f.plane.secrets[tenantNS+"/ds-aws-events"] = map[string][]byte{"AWS_ACCESS_KEY_ID": []byte("AK"), "AWS_SECRET_ACCESS_KEY": []byte("SK")}
	f.plane.secrets[tenantNS+"/ds-git"] = map[string][]byte{"GIT_TOKEN": []byte("tok")}
	return f
}

func adminScope(t *testing.T) domain.Scope { return scope(t, "tenant-a", false, "") }

func etlInput() PipelineInput {
	spec := etlSpec()
	for i := range spec.Steps {
		spec.Steps[i].SecretRefs = nil
	}
	return PipelineInput{Name: "orders-etl", Mode: domain.ModeForm, Spec: &spec}
}

func findObj(objs []map[string]interface{}, kind string) map[string]interface{} {
	for _, o := range objs {
		if o["kind"] == kind {
			return o
		}
	}
	return nil
}

// ---- tests --------------------------------------------------------------------------

func TestPipeline_PermissionsPerAction(t *testing.T) {
	f := newPipelineFixture()
	ctx := context.Background()
	if _, err := f.svc.Create(ctx, scope(t, "tenant-a", false, "none"), etlInput()); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("created a pipeline without data-pipelines:write: %v", err)
	}
	view, err := f.svc.Create(ctx, scope(t, "tenant-a", false, "data-pipelines:write"), etlInput())
	if err != nil {
		t.Fatal(err)
	}
	// write doesn't include run or delete.
	if _, err := f.svc.Run(ctx, scope(t, "tenant-a", false, "data-pipelines:write"), "host", view.ID, nil); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("ran without data-pipelines:execute: %v", err)
	}
	if _, err := f.svc.Run(ctx, scope(t, "tenant-a", false, "data-pipelines:execute"), "host", view.ID, nil); err != nil {
		t.Fatalf("run with data-pipelines:execute: %v", err)
	}
	if err := f.svc.Delete(ctx, scope(t, "tenant-a", false, "data-pipelines:write,data-pipelines:execute"), view.ID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("deleted without data-pipelines:delete: %v", err)
	}
	// Reading needs nothing beyond tenant membership.
	if _, err := f.svc.Get(ctx, scope(t, "tenant-a", false, "none"), view.ID); err != nil {
		t.Fatalf("read without permissions: %v", err)
	}
	if err := f.svc.Delete(ctx, scope(t, "tenant-a", false, "data-pipelines:delete"), view.ID); err != nil {
		t.Fatalf("delete with data-pipelines:delete: %v", err)
	}
}

func TestPipeline_TriggersCompileToEventObjects(t *testing.T) {
	f := newPipelineFixture()
	in := etlInput()
	in.Triggers = []domain.EventTrigger{
		{Name: "orders-landed", Type: domain.TriggerSQS,
			SQS:        &domain.SQSTrigger{Queue: "orders-landing", Region: "eu-west-2", Secret: "aws-events", KeyFilter: `^orders/.*\.parquet$`},
			Parameters: []domain.TriggerParameter{{Name: "source-system", Path: "body.Records.0.s3.object.key"}}},
		{Name: "manual-hook", Type: domain.TriggerWebhook},
	}
	view, err := f.svc.Create(context.Background(), adminScope(t), in)
	if err != nil {
		t.Fatal(err)
	}
	objs := f.events.objs[view.ID]
	es, sensor, ing := findObj(objs, "EventSource"), findObj(objs, "Sensor"), findObj(objs, "Ingress")
	if es == nil || sensor == nil || ing == nil {
		t.Fatalf("missing event objects: %v", objs)
	}
	sqs := es["spec"].(map[string]interface{})["sqs"].(map[string]interface{})["orders-landed"].(map[string]interface{})
	if sqs["queue"] != "orders-landing" || sqs["accessKey"].(map[string]interface{})["name"] != EventObjectsBase(view.ID)+"-aws-events" {
		t.Fatalf("sqs event = %v", sqs)
	}
	// The tenant secret was copied into the events namespace.
	var copied bool
	for _, o := range objs {
		if o["kind"] == "Secret" && o["metadata"].(map[string]interface{})["name"] == EventObjectsBase(view.ID)+"-aws-events" {
			copied = o["stringData"].(map[string]interface{})["AWS_ACCESS_KEY_ID"] == "AK"
		}
	}
	if !copied {
		t.Fatal("SQS credentials not copied for the event source")
	}

	spec := sensor["spec"].(map[string]interface{})
	if spec["template"].(map[string]interface{})["serviceAccountName"] != "pipeline-sensor" {
		t.Fatalf("sensor account = %v", spec["template"])
	}
	trig := spec["triggers"].([]interface{})[0].(map[string]interface{})["template"].(map[string]interface{})["k8s"].(map[string]interface{})
	wf := trig["source"].(map[string]interface{})["resource"].(map[string]interface{})
	wfMeta := wf["metadata"].(map[string]interface{})
	if wfMeta["namespace"] != domain.TenantNamespace("tenant-a") ||
		wfMeta["labels"].(map[string]interface{})[LabelInstanceID] != ControllerInstanceID ||
		wf["spec"].(map[string]interface{})["workflowTemplateRef"].(map[string]interface{})["name"] != "dp-orders-etl-v1" {
		t.Fatalf("triggered workflow = %v", wf)
	}
	param := trig["parameters"].([]interface{})[0].(map[string]interface{})
	if param["dest"] != "spec.arguments.parameters.0.value" || param["src"].(map[string]interface{})["dataKey"] != "body.Records.0.s3.object.key" {
		t.Fatalf("parameter mapping = %v", param)
	}
	dep := spec["dependencies"].([]interface{})[0].(map[string]interface{})
	if dep["filters"] == nil {
		t.Fatal("S3 key filter missing")
	}

	// The webhook has a stable token and a public URL.
	f.events.secrets[EventObjectsBase(view.ID)+"-webhook"] = map[string][]byte{"token": []byte("t0k")}
	info, err := f.svc.WebhookInfo(context.Background(), adminScope(t), view.ID, "manual-hook")
	if err != nil || info.Token != "t0k" || info.URL != "https://events.example.com/pipelines/"+view.ID+"/manual-hook" {
		t.Fatalf("webhook info = %+v, %v", info, err)
	}
	if _, err := f.svc.WebhookInfo(context.Background(), scope(t, "tenant-a", false, "data-pipelines:execute"), view.ID, "manual-hook"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("read the webhook token without data-pipelines:write: %v", err)
	}

	// Removing the triggers removes the objects.
	in2 := settingsInput(clonePipeline(f.repo.p[view.ID]))
	in2.Triggers = nil
	if _, err := f.svc.Update(context.Background(), adminScope(t), view.ID, in2); err != nil {
		t.Fatal(err)
	}
	if len(f.events.objs[view.ID]) != 0 {
		t.Fatalf("event objects left after removing triggers: %v", f.events.objs[view.ID])
	}
}

func TestPipeline_TriggerValidation(t *testing.T) {
	f := newPipelineFixture()
	in := etlInput()
	in.Triggers = []domain.EventTrigger{
		{Name: "bad", Type: domain.TriggerSQS, SQS: &domain.SQSTrigger{Queue: "q", Region: "eu-west-2", Secret: "slack"},
			Parameters: []domain.TriggerParameter{{Name: "nope", Path: "body.x"}}},
		{Name: "k", Type: domain.TriggerKafka, Kafka: &domain.KafkaTrigger{Brokers: []string{"broker"}, Topic: "orders"}},
	}
	_, err := f.svc.Create(context.Background(), adminScope(t), in)
	var verr *ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("got %v", err)
	}
	all := strings.Join(verr.Errors, "\n")
	for _, want := range []string{"has no AWS_ACCESS_KEY_ID", "undeclared parameter \"nope\"", "must be host:port"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in %v", want, verr.Errors)
		}
	}
}

const gitPipelineV1 = `apiVersion: kubeopera.io/v1alpha1
kind: DataPipeline
spec:
  steps:
    - name: extract
      image: alpine:3.20
      command: [sh, -c]
      args: ["echo v1"]
`

func TestPipeline_GitSourcedVersionsFollowCommits(t *testing.T) {
	f := newPipelineFixture()
	f.git.commit = ports.GitCommit{SHA: "aaaaaaa111", Message: "first\n\nbody"}
	f.git.files["aaaaaaa111"] = gitPipelineV1
	in := PipelineInput{Name: "from-git", Source: domain.SourceGit,
		Git: &domain.GitSource{Provider: "github", Repository: "acme/etl", Branch: "main", Path: "pipelines/p.yaml", Secret: "git"}}
	view, err := f.svc.Create(context.Background(), adminScope(t), in)
	if err != nil {
		t.Fatal(err)
	}
	if view.Current.Spec.Steps[0].Args[0] != "echo v1" || view.GitStatus.Commit != "aaaaaaa111" || !strings.HasPrefix(view.Current.Comment, "Git aaaaaaa: first") {
		t.Fatalf("created from git = %+v / %+v", view.Current, view.GitStatus)
	}

	// Editing the definition in the UI is refused.
	edit := settingsInput(clonePipeline(f.repo.p[view.ID]))
	spec := *view.Current.Spec
	spec.Steps = append([]domain.Step{}, spec.Steps...)
	spec.Steps[0].Args = []string{"echo edited"}
	edit.Spec = &spec
	if _, err := f.svc.Update(context.Background(), adminScope(t), view.ID, edit); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("UI edit of a Git pipeline: got %v", err)
	}

	// Same commit: no new version.
	if _, err := f.svc.SyncNow(context.Background(), adminScope(t), view.ID); err != nil {
		t.Fatal(err)
	}
	if n := len(f.repo.versions[view.ID]); n != 1 {
		t.Fatalf("a no-op sync made %d versions", n)
	}

	// A new commit: a new version.
	f.git.commit = ports.GitCommit{SHA: "bbbbbbb222", Message: "v2"}
	f.git.files["bbbbbbb222"] = strings.Replace(gitPipelineV1, "echo v1", "echo v2", 1)
	if _, err := f.svc.SyncNow(context.Background(), adminScope(t), view.ID); err != nil {
		t.Fatal(err)
	}
	p, cur, _ := f.svc.load(context.Background(), domain.Scope{Admin: true}, view.ID)
	if p.CurrentVersion != 2 || cur.Spec.Steps[0].Args[0] != "echo v2" || p.GitStatus.Commit != "bbbbbbb222" {
		t.Fatalf("after a new commit: v%d %v %+v", p.CurrentVersion, cur.Spec.Steps[0].Args, p.GitStatus)
	}

	// A broken commit keeps v2 running and records the error.
	f.git.commit = ports.GitCommit{SHA: "ccccccc333", Message: "oops"}
	f.git.files["ccccccc333"] = "apiVersion: kubeopera.io/v1alpha1\nkind: DataPipeline\nspec:\n  stepz: []\n"
	if _, err := f.svc.SyncNow(context.Background(), adminScope(t), view.ID); err == nil {
		t.Fatal("a broken commit must fail the sync")
	}
	p, _, _ = f.svc.load(context.Background(), domain.Scope{Admin: true}, view.ID)
	if p.CurrentVersion != 2 || !strings.Contains(p.GitStatus.Error, "stepz") || p.GitStatus.Commit != "bbbbbbb222" {
		t.Fatalf("after a broken commit: v%d %+v", p.CurrentVersion, p.GitStatus)
	}
}

func TestParseDefinition(t *testing.T) {
	var in PipelineInput
	if err := ParseDefinition([]byte(validYAML), &in); err != nil || in.Mode != domain.ModeYAML || in.YAML == "" {
		t.Fatalf("WorkflowTemplate: %v, mode %s", err, in.Mode)
	}
	in = PipelineInput{}
	if err := ParseDefinition([]byte(gitPipelineV1), &in); err != nil || in.Mode != domain.ModeForm || in.Spec.Steps[0].Name != "extract" {
		t.Fatalf("DataPipeline: %v, %+v", err, in.Spec)
	}
	if err := ParseDefinition([]byte("apiVersion: apps/v1\nkind: Deployment\n"), &in); err == nil {
		t.Fatal("other kinds must be refused")
	}
	typo := strings.Replace(gitPipelineV1, "image:", "imgae:", 1)
	if err := ParseDefinition([]byte(typo), &in); err == nil || !strings.Contains(err.Error(), "imgae") {
		t.Fatalf("an unknown field must be reported, got %v", err)
	}
}

type fakeNotifier struct {
	slack []ports.NotificationMessage
	pd    []bool
}

func (f *fakeNotifier) Slack(_ context.Context, _ string, m ports.NotificationMessage) error {
	f.slack = append(f.slack, m)
	return nil
}
func (f *fakeNotifier) PagerDuty(_ context.Context, _ string, _ ports.NotificationMessage, resolve bool) error {
	f.pd = append(f.pd, resolve)
	return nil
}

type memClaims struct{ seen map[string]bool }

func (m *memClaims) ClaimNotification(_ context.Context, uid, ch string) (bool, error) {
	if m.seen[uid+ch] {
		return false, nil
	}
	m.seen[uid+ch] = true
	return true, nil
}
func (m *memClaims) FinishNotification(context.Context, string, string, string, string) error {
	return nil
}

func TestNotifications_OncePerRunAndChannel(t *testing.T) {
	repo := newMemPipelines()
	plane := newFakePlane()
	ns := domain.TenantNamespace("tenant-a")
	plane.secrets[ns+"/ds-slack"] = map[string][]byte{SlackWebhookKey: []byte("https://hooks.slack.com/x")}
	plane.secrets[ns+"/ds-pd"] = map[string][]byte{PagerDutyRoutingKey: []byte("rk")}
	repo.p["p1"] = &domain.DataPipeline{ID: "p1", TenantID: "tenant-a", Name: "orders-etl", Namespace: ns,
		Notifications: []domain.NotificationRule{
			{Type: domain.NotifySlack, Secret: "slack", On: []string{"failed"}},
			{Type: domain.NotifyPagerDuty, Secret: "pd", On: []string{"failed"}},
		}}
	sender := &fakeNotifier{}
	n := NewNotificationService(repo, &memClaims{seen: map[string]bool{}}, &memActions{}, plane, sender, "https://app.kubeopera.io", slog.New(slog.NewTextHandler(io.Discard, nil)))
	pid := "p1"
	now := time.Now()
	failed := &domain.WorkflowRecord{UID: "u1", ClusterID: "host", Namespace: ns, Name: "dp-orders-etl-1", Phase: domain.PhaseFailed,
		Source: domain.SourceDataPipeline, DataPipelineID: &pid, FinishedAt: &now,
		DAGSnapshot: []domain.DAGNode{{ID: "n", DisplayName: "transform", Type: "Pod", Phase: "Failed", Message: "exit code 2", FinishedAt: &now}}}
	n.handle(context.Background(), failed)
	n.handle(context.Background(), failed) // a resync sees it again
	if len(sender.slack) != 1 || len(sender.pd) != 1 || sender.pd[0] {
		t.Fatalf("failed run: slack %d, pagerduty %v", len(sender.slack), sender.pd)
	}
	if sender.slack[0].FailedStep != "transform" || !strings.HasSuffix(sender.slack[0].URL, "/workflows/host/"+ns+"/dp-orders-etl-1") {
		t.Fatalf("message = %+v", sender.slack[0])
	}
	ok := *failed
	ok.UID, ok.Phase, ok.DAGSnapshot = "u2", domain.PhaseSucceeded, nil
	n.handle(context.Background(), &ok)
	if len(sender.slack) != 1 || len(sender.pd) != 2 || !sender.pd[1] {
		t.Fatalf("success: slack must stay quiet (failed only), PagerDuty resolves: slack %d pd %v", len(sender.slack), sender.pd)
	}

	// History (finished long ago) isn't news.
	old := now.Add(-3 * time.Hour)
	stale := *failed
	stale.UID, stale.FinishedAt = "u3", &old
	n.Observe(&stale)
	if len(n.queue) != 0 {
		t.Fatal("a run that finished hours ago was queued")
	}
}
