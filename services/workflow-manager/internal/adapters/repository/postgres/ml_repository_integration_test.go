package postgres

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
)

func TestMLRepository_RegistryAndDeployments(t *testing.T) {
	db := openTestDB(t)
	r := NewRepository(db)
	ctx := context.Background()
	uri := func(n int) string { return fmt.Sprintf("s3://b/models/t1/fraud/v%d/", n) }

	// Concurrent registrations get consecutive versions; a replayed run
	// gets its own version back.
	var wg sync.WaitGroup
	errs := make(chan error, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			m := &domain.MLModel{TenantID: "t1", Name: "fraud", Framework: "sklearn"}
			v := &domain.MLModelVersion{RunUID: fmt.Sprintf("run-%d", i), Scorecard: map[string]float64{"accuracy": 0.9}}
			if _, err := r.RegisterVersion(ctx, m, v, uri); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	m, err := r.FindModel(ctx, "t1", "fraud")
	if err != nil || m == nil || m.LatestVersion != 5 || m.Framework != "sklearn" {
		t.Fatalf("model = %+v %v", m, err)
	}
	again := &domain.MLModelVersion{RunUID: "run-3"}
	created, err := r.RegisterVersion(ctx, &domain.MLModel{TenantID: "t1", Name: "fraud", Framework: "sklearn"}, again, uri)
	if err != nil || created || again.Version == 0 || again.URI != uri(again.Version) {
		t.Fatalf("replay: created=%v v=%+v err=%v", created, again, err)
	}
	if other, _ := r.GetModel(ctx, "t2", m.ID); other != nil {
		t.Fatal("another tenant read the model")
	}

	v2, _ := r.GetModelVersion(ctx, m.ID, 2)
	v2.Status = domain.ModelCandidate
	v2.GateResult = &domain.GateResult{Passed: true}
	if err := r.UpdateModelVersion(ctx, v2); err != nil {
		t.Fatal(err)
	}
	two := 2
	if err := r.SetProductionVersion(ctx, m.ID, &two); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.GetModel(ctx, "t1", m.ID); *got.ProductionVersion != 2 {
		t.Fatalf("production = %v", got.ProductionVersion)
	}

	dep := &domain.MLDeployment{ModelID: m.ID, TenantID: "t1", Env: domain.EnvProduction, Namespace: "kubeopera-serve-t1",
		Service: "fraud", Version: &two, Status: domain.DeployReady, Host: "fraud.t1.models.example.com", TokenHash: "abc"}
	if err := r.SaveDeployment(ctx, dep); err != nil {
		t.Fatal(err)
	}
	dep.Status = domain.DeployCanary
	if err := r.SaveDeployment(ctx, dep); err != nil { // upsert
		t.Fatal(err)
	}
	got, err := r.DeploymentByHost(ctx, "fraud.t1.models.example.com")
	if err != nil || got == nil || got.Status != domain.DeployCanary || got.TokenHash != "abc" {
		t.Fatalf("by host = %+v %v", got, err)
	}

	a := &domain.MLStageAction{RunUID: "run-1", Stage: domain.StageApprove, Result: "waiting", State: map[string]string{"model": "fraud"}}
	if err := r.SaveStageAction(ctx, a); err != nil {
		t.Fatal(err)
	}
	list, err := r.ListStageActions(ctx, domain.StageApprove, "waiting")
	if err != nil || len(list) != 1 || list[0].State["model"] != "fraud" {
		t.Fatalf("waiting = %+v %v", list, err)
	}
	a.Result = "succeeded"
	_ = r.SaveStageAction(ctx, a)
	if list, _ := r.ListStageActions(ctx, domain.StageApprove, "waiting"); len(list) != 0 {
		t.Fatal("decided approval still waiting")
	}
}
