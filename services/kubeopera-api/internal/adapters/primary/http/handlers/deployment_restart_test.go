package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

type fakeRestarter struct {
	status    *ports.RolloutStatus
	restarted []string
}

func (f *fakeRestarter) GetRolloutStatus(_ context.Context, cloudSpaceID, _, ns, name string) (*ports.RolloutStatus, error) {
	if cloudSpaceID != "" {
		panic("restart must target the host cluster")
	}
	if ns == "shop" && name == "web" {
		return f.status, nil
	}
	return nil, nil
}

func (f *fakeRestarter) RestartDeployment(_ context.Context, _, _, ns, name string) error {
	f.restarted = append(f.restarted, ns+"/"+name)
	return nil
}

func TestDeploymentRestart(t *testing.T) {
	f := &fakeRestarter{status: &ports.RolloutStatus{DesiredReplicas: 3, AvailableReplicas: 2, Image: "shop/web:1.4"}}
	h := NewDeploymentRestartHandler(f, zap.NewNop())
	post := func(url, body string) (int, restartResult) {
		w := httptest.NewRecorder()
		h.Restart(w, httptest.NewRequest(http.MethodPost, url, strings.NewReader(body)))
		var out restartResult
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}

	code, out := post("/internal/v1/deployments/restart?dry_run=true", `{"namespace":"shop","deployment_name":"web"}`)
	if code != 200 || !out.DryRun || out.Replicas != 3 || !strings.Contains(out.Plan, "shop/web:1.4") {
		t.Fatalf("dry run: %d %+v", code, out)
	}
	if len(f.restarted) != 0 {
		t.Fatal("a dry run restarted the deployment")
	}

	if code, out = post("/internal/v1/deployments/restart", `{"namespace":"shop","deployment_name":"web","reason":"stuck pods"}`); code != 200 || out.DryRun {
		t.Fatalf("restart: %d %+v", code, out)
	}
	if len(f.restarted) != 1 || f.restarted[0] != "shop/web" {
		t.Fatalf("restarted %v", f.restarted)
	}

	for body, want := range map[string]int{
		`{"namespace":"shop","deployment_name":"nope"}`:        404,
		`{"namespace":"kube-system","deployment_name":"web"}`: 403,
		`{"namespace":"shop"}`:                                 400,
		`not json`:                                             400,
	} {
		if code, _ := post("/internal/v1/deployments/restart", body); code != want {
			t.Errorf("%s: got %d, want %d", body, code, want)
		}
	}
	if len(f.restarted) != 1 {
		t.Fatalf("refused requests restarted something: %v", f.restarted)
	}
}

func TestDeploymentRestartNoCluster(t *testing.T) {
	w := httptest.NewRecorder()
	NewDeploymentRestartHandler(nil, zap.NewNop()).Restart(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{}`)))
	if w.Code != 503 {
		t.Fatalf("got %d", w.Code)
	}
}
