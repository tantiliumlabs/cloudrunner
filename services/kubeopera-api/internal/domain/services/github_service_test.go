package services

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	pkgerrors "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/pkg/errors"
)

type fakeGitHubApp struct {
	accounts    []models.GitHubAccount
	repos       map[int64][]models.GitHubRepo
	root        []string
	files       map[string][]byte
	tokenCalls  []string
	gotCode     string
	reposErrFor map[int64]error
}

func (f *fakeGitHubApp) InstallURL(state string) string {
	return "https://github.test/apps/tantilium-dev/installations/new?state=" + url.QueryEscape(state)
}

func (f *fakeGitHubApp) UserInstallations(_ context.Context, code string) ([]models.GitHubAccount, error) {
	f.gotCode = code
	return f.accounts, nil
}

func (f *fakeGitHubApp) Repositories(_ context.Context, id int64) ([]models.GitHubRepo, error) {
	if err := f.reposErrFor[id]; err != nil {
		return nil, err
	}
	return f.repos[id], nil
}

func (f *fakeGitHubApp) Branches(context.Context, int64, string) ([]models.GitHubBranch, error) {
	return []models.GitHubBranch{{Name: "main"}}, nil
}

func (f *fakeGitHubApp) RootFiles(context.Context, int64, string, string) ([]string, error) {
	return f.root, nil
}

func (f *fakeGitHubApp) FileContent(_ context.Context, _ int64, _, _, path string) ([]byte, error) {
	return f.files[path], nil
}

func (f *fakeGitHubApp) RepoToken(_ context.Context, id int64, fullName string) (string, error) {
	f.tokenCalls = append(f.tokenCalls, fullName)
	return "ghs_scoped", nil
}

type memInstallations struct {
	rows map[string]map[int64]*models.GitHubInstallation
}

func newMemInstallations() *memInstallations {
	return &memInstallations{rows: map[string]map[int64]*models.GitHubInstallation{}}
}

func (m *memInstallations) Save(_ context.Context, i *models.GitHubInstallation) error {
	if m.rows[i.TenantID] == nil {
		m.rows[i.TenantID] = map[int64]*models.GitHubInstallation{}
	}
	m.rows[i.TenantID][i.InstallationID] = i
	return nil
}

func (m *memInstallations) ListByTenant(_ context.Context, t string) ([]*models.GitHubInstallation, error) {
	out := []*models.GitHubInstallation{}
	for _, i := range m.rows[t] {
		out = append(out, i)
	}
	return out, nil
}

func (m *memInstallations) Exists(_ context.Context, t string, id int64) (bool, error) {
	_, ok := m.rows[t][id]
	return ok, nil
}

func (m *memInstallations) Delete(_ context.Context, t string, id int64) error {
	delete(m.rows[t], id)
	return nil
}

func newTestGitHubService(app *fakeGitHubApp) (*GitHubService, *memInstallations) {
	repo := newMemInstallations()
	return NewGitHubService(app, repo, []byte("test-key")), repo
}

func stateFrom(t *testing.T, installURL string) string {
	t.Helper()
	u, err := url.Parse(installURL)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("state")
}

func isCode(err error, code string) bool {
	var appErr *pkgerrors.AppError
	return errors.As(err, &appErr) && appErr.Code == code
}

func TestGitHubConnectNeedsTheUsersOwnStateAndAccess(t *testing.T) {
	app := &fakeGitHubApp{accounts: []models.GitHubAccount{{InstallationID: 42, Login: "acme", Type: "Organization"}}}
	svc, repo := newTestGitHubService(app)
	state := stateFrom(t, svc.InstallURL("tenant-a", "user-1"))

	if _, err := svc.Connect(context.Background(), "tenant-b", "user-1", "", "code", 42, state); !isCode(err, "VALIDATION_ERROR") {
		t.Fatalf("another tenant's state must be refused, got %v", err)
	}
	if _, err := svc.Connect(context.Background(), "tenant-a", "user-2", "", "code", 42, state); !isCode(err, "VALIDATION_ERROR") {
		t.Fatalf("another user's state must be refused, got %v", err)
	}
	if _, err := svc.Connect(context.Background(), "tenant-a", "user-1", "", "code", 42, state+"x"); !isCode(err, "VALIDATION_ERROR") {
		t.Fatalf("a tampered state must be refused, got %v", err)
	}
	// The user can't access installation 7, whatever the URL says.
	if _, err := svc.Connect(context.Background(), "tenant-a", "user-1", "", "code", 7, state); !isCode(err, "VALIDATION_ERROR") {
		t.Fatalf("an installation the user can't access must be refused, got %v", err)
	}
	if ok, _ := repo.Exists(context.Background(), "tenant-a", 7); ok {
		t.Fatal("refused installation was saved")
	}

	inst, err := svc.Connect(context.Background(), "tenant-a", "user-1", "u@acme.test", "code", 42, state)
	if err != nil {
		t.Fatal(err)
	}
	if app.gotCode != "code" || inst.AccountLogin != "acme" || inst.ConnectedByEmail != "u@acme.test" {
		t.Fatalf("unexpected installation %+v (code %q)", inst, app.gotCode)
	}
	if ok, _ := repo.Exists(context.Background(), "tenant-a", 42); !ok {
		t.Fatal("installation not saved")
	}
}

func TestGitHubStateExpires(t *testing.T) {
	svc, _ := newTestGitHubService(&fakeGitHubApp{accounts: []models.GitHubAccount{{InstallationID: 42}}})
	start := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return start }
	state := stateFrom(t, svc.InstallURL("t", "u"))
	svc.now = func() time.Time { return start.Add(installStateTTL + time.Second) }
	if _, err := svc.Connect(context.Background(), "t", "u", "", "code", 42, state); !isCode(err, "VALIDATION_ERROR") {
		t.Fatalf("expired state accepted: %v", err)
	}
}

func TestGitHubCallsNeedTheTenantsOwnInstallation(t *testing.T) {
	app := &fakeGitHubApp{}
	svc, repo := newTestGitHubService(app)
	_ = repo.Save(context.Background(), &models.GitHubInstallation{TenantID: "tenant-a", InstallationID: 42})
	ctx := context.Background()

	if _, err := svc.RepoToken(ctx, "tenant-b", 42, "acme/web"); !isCode(err, "NOT_FOUND") {
		t.Fatalf("token for another tenant's installation: %v", err)
	}
	if _, err := svc.Branches(ctx, "tenant-b", 42, "acme/web"); !isCode(err, "NOT_FOUND") {
		t.Fatalf("branches for another tenant's installation: %v", err)
	}
	if _, err := svc.Detect(ctx, "tenant-b", 42, "acme/web", "main"); !isCode(err, "NOT_FOUND") {
		t.Fatalf("detect for another tenant's installation: %v", err)
	}
	if err := svc.Disconnect(ctx, "tenant-b", 42); !isCode(err, "NOT_FOUND") {
		t.Fatalf("disconnect of another tenant's installation: %v", err)
	}
	if len(app.tokenCalls) != 0 {
		t.Fatal("a token was minted for another tenant")
	}

	if tok, err := svc.RepoToken(ctx, "tenant-a", 42, "acme/web"); err != nil || tok != "ghs_scoped" {
		t.Fatalf("own installation: %q %v", tok, err)
	}
}

func TestGitHubRepositoriesSkipsRemovedInstallations(t *testing.T) {
	app := &fakeGitHubApp{
		repos:       map[int64][]models.GitHubRepo{1: {{FullName: "acme/web", InstallationID: 1}}},
		reposErrFor: map[int64]error{2: ports.ErrGitHubNotFound},
	}
	svc, repo := newTestGitHubService(app)
	_ = repo.Save(context.Background(), &models.GitHubInstallation{TenantID: "t", InstallationID: 1})
	_ = repo.Save(context.Background(), &models.GitHubInstallation{TenantID: "t", InstallationID: 2})

	repos, unavailable, err := svc.Repositories(context.Background(), "t")
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 1 || repos[0].FullName != "acme/web" || len(unavailable) != 1 || unavailable[0] != 2 {
		t.Fatalf("repos %+v unavailable %v", repos, unavailable)
	}
}

func TestDetectReadsOnlyFilesThatExist(t *testing.T) {
	app := &fakeGitHubApp{
		root:  []string{"Dockerfile", "go.mod", "README.md"},
		files: map[string][]byte{"Dockerfile": []byte("FROM golang:1.24\nEXPOSE 9000\n"), "go.mod": []byte("module x\n")},
	}
	svc, repo := newTestGitHubService(app)
	_ = repo.Save(context.Background(), &models.GitHubInstallation{TenantID: "t", InstallationID: 1})
	d, err := svc.Detect(context.Background(), "t", 1, "acme/api", "main")
	if err != nil {
		t.Fatal(err)
	}
	if !d.Dockerfile || d.Runtime != "go" || d.PortHint != 9000 {
		t.Fatalf("detection %+v", d)
	}
}

func TestDetectRepo(t *testing.T) {
	cases := []struct {
		name                      string
		root                      []string
		files                     map[string][]byte
		runtime, framework, start string
		port                      int
		dockerfile                bool
		evidenceFile              string
		evidenceLine              int
	}{
		{
			name: "next.js without a Dockerfile",
			root: []string{"package.json"},
			files: map[string][]byte{"package.json": []byte(
				"{\n  \"scripts\": {\n    \"start\": \"next start\"\n  },\n  \"dependencies\": {\n    \"next\": \"16.0.0\",\n    \"react\": \"19\"\n  }\n}\n")},
			runtime: "node", framework: "Next.js", start: "npm start", port: 3000,
			evidenceFile: "package.json", evidenceLine: 6,
		},
		{
			name:    "flask in requirements",
			root:    []string{"requirements.txt", "Dockerfile"},
			files:   map[string][]byte{"requirements.txt": []byte("gunicorn==22\nFlask==3.0\n"), "Dockerfile": []byte("# base\nFROM python:3.12\n")},
			runtime: "python", framework: "Flask", port: 5000, dockerfile: true,
			evidenceFile: "Dockerfile", evidenceLine: 2,
		},
		{
			name:    "dockerfile port wins over the framework default",
			root:    []string{"Dockerfile", "go.mod"},
			files:   map[string][]byte{"Dockerfile": []byte("FROM golang\nexpose 8081/tcp\n"), "go.mod": []byte("module x\n\nrequire github.com/go-chi/chi/v5 v5.0.0\n")},
			runtime: "go", framework: "chi", port: 8081, dockerfile: true,
			evidenceFile: "Dockerfile", evidenceLine: 1,
		},
		{
			name: "nothing recognisable",
			root: []string{"README.md"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := DetectRepo("acme/web", "main", c.root, c.files)
			if d.Runtime != c.runtime || d.Framework != c.framework || d.StartHint != c.start || d.PortHint != c.port || d.Dockerfile != c.dockerfile {
				t.Fatalf("got %+v", d)
			}
			if c.evidenceFile == "" {
				if len(d.Evidence) != 0 {
					t.Fatalf("unexpected evidence %+v", d.Evidence)
				}
				return
			}
			e := d.Evidence[0]
			if e.File != c.evidenceFile || e.Line != c.evidenceLine {
				t.Fatalf("first evidence %+v", e)
			}
			if !strings.HasPrefix(e.URL, "https://github.com/acme/web/blob/main/"+c.evidenceFile) {
				t.Fatalf("evidence url %s", e.URL)
			}
		})
	}
}
