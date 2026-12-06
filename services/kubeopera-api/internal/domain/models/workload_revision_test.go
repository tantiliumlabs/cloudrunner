package models

import (
	"encoding/json"
	"testing"
)

func TestWorkloadRevision(t *testing.T) {
	base := func() *App {
		return &App{
			Image:    "busybox:1",
			Workload: &Workload{Command: []string{"migrate"}},
			Configuration: Configuration{
				EnvVars:   []EnvVar{{Key: "MODE", Value: "prod"}},
				Resources: Resources{Limits: ResourceSpec{CPU: "50m"}},
			},
		}
	}
	want := WorkloadRevision(base())

	for name, change := range map[string]func(*App){
		"image":   func(a *App) { a.Image = "busybox:2" },
		"command": func(a *App) { a.Workload.Command = []string{"seed"} },
		"args":    func(a *App) { a.Workload.Args = []string{"--all"} },
		"env":     func(a *App) { a.Configuration.EnvVars[0].Value = "dev" },
		"sealed":  func(a *App) { a.Configuration.EnvVars[0].Sealed = "AgX" },
		"size":    func(a *App) { a.Configuration.Resources.Limits.CPU = "1" },
	} {
		a := base()
		change(a)
		if WorkloadRevision(a) == want {
			t.Errorf("%s change kept the revision", name)
		}
	}

	retries := 5
	same := base()
	same.Workload.Retries = &retries
	same.Name, same.Status = "renamed", AppStatusFailed
	if WorkloadRevision(same) != want {
		t.Error("a change that isn't part of the run moved the revision")
	}

	// Must survive the trip through the JSONB columns, or a stored app would
	// never match its own live Job.
	raw, err := json.Marshal(base())
	if err != nil {
		t.Fatal(err)
	}
	var stored App
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	if WorkloadRevision(&stored) != want {
		t.Error("revision changed after a JSON round trip")
	}
}
