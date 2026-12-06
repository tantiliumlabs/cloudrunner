package models

import (
	"context"
	"time"
)

// DeployEvent records one change that reached an app's running version or
// shape -- who made it, what it was, and when. Kubernetes ReplicaSets (the
// source of deployment history) carry no author, so this is the only record
// of "who deployed" and the change feed incidents correlate against.
type DeployEvent struct {
	ID           string         `json:"id"`
	AppID        string         `json:"app_id"`
	AppName      string         `json:"app_name"`
	TenantID     string         `json:"-"`
	CloudSpaceID string         `json:"cloud_space_id,omitempty"`
	Kind         DeployKind     `json:"kind"`
	Version      string         `json:"version,omitempty"`
	Image        string         `json:"image,omitempty"`
	Commit       string         `json:"commit,omitempty"`
	ActorKind    ActorKind      `json:"actor_kind"`
	ActorID      string         `json:"actor_id,omitempty"`
	ActorEmail   string         `json:"actor_email,omitempty"`
	Detail       map[string]any `json:"detail,omitempty"`
	CreatedAt    time.Time      `json:"created_at"`

	// Set when read from the feed, never stored. See ChangeType.
	ChangeType      ChangeType `json:"change_type,omitempty"`
	AppDeleted      bool       `json:"app_deleted,omitempty"`
	PreviousImage   string     `json:"previous_image,omitempty"`
	PreviousVersion string     `json:"previous_version,omitempty"`
}

// ChangeType says what an event meant for the app, in the terms the feed is
// read in. Kind alone can't: a "update" may or may not have released anything.
type ChangeType string

const (
	ChangeNewApp     ChangeType = "new_app"
	ChangeNewVersion ChangeType = "new_version"
	ChangeRollback   ChangeType = "rollback"
	ChangeSettings   ChangeType = "settings"
	ChangeScale      ChangeType = "scale"
	ChangeRemoved    ChangeType = "removed"
)

// Valid reports whether t is a known change type (for request validation).
func (t ChangeType) Valid() bool {
	switch t {
	case ChangeNewApp, ChangeNewVersion, ChangeRollback, ChangeSettings, ChangeScale, ChangeRemoved:
		return true
	}
	return false
}

// IsDeploy reports whether the change put a version into service. Deploys of
// apps deleted since still count: they happened, and so did their cost.
func (t ChangeType) IsDeploy() bool {
	return t == ChangeNewApp || t == ChangeNewVersion || t == ChangeRollback
}

// DeploySummary counts a set of events by what they meant.
type DeploySummary struct {
	ByType map[ChangeType]int `json:"by_type"`
	// Deploys is the sum of the deploy types, and OnDeletedApps how many of
	// those belong to apps that no longer exist.
	Deploys       int `json:"deploys"`
	OnDeletedApps int `json:"deploys_on_deleted_apps"`
	OtherChanges  int `json:"other_changes"`
}

// Add counts n events of one type.
func (s *DeploySummary) Add(t ChangeType, appDeleted bool, n int) {
	if s.ByType == nil {
		s.ByType = map[ChangeType]int{}
	}
	s.ByType[t] += n
	if !t.IsDeploy() {
		s.OtherChanges += n
		return
	}
	s.Deploys += n
	if appDeleted {
		s.OnDeletedApps += n
	}
}

// Matching is how many events have one of the types; all of them if none given.
func (s DeploySummary) Matching(types []ChangeType) int {
	if len(types) == 0 {
		return s.Deploys + s.OtherChanges
	}
	n := 0
	for _, t := range types {
		n += s.ByType[t]
	}
	return n
}

type DeployKind string

const (
	DeployKindCreate   DeployKind = "create"
	DeployKindUpdate   DeployKind = "update"
	DeployKindRollback DeployKind = "rollback"
	DeployKindScale    DeployKind = "scale"
	DeployKindImage    DeployKind = "image"
	DeployKindDelete   DeployKind = "delete"
)

type ActorKind string

const (
	ActorUser   ActorKind = "user"
	ActorCI     ActorKind = "ci"
	ActorSystem ActorKind = "system"
)

// Actor is who is making a change. Set once per request by the auth layer
// (a signed-in user) or a service entry point (CI); domain services read it
// without depending on HTTP middleware.
type Actor struct {
	Kind  ActorKind
	ID    string
	Email string
}

type actorCtxKey struct{}
type deployKindCtxKey struct{}

func WithActor(ctx context.Context, a Actor) context.Context {
	return context.WithValue(ctx, actorCtxKey{}, a)
}

// ActorFrom returns the request's actor, or a system actor when none was set
// (background jobs, tests).
func ActorFrom(ctx context.Context) Actor {
	if a, ok := ctx.Value(actorCtxKey{}).(Actor); ok && a.Kind != "" {
		return a
	}
	return Actor{Kind: ActorSystem}
}

type deployIntent struct {
	kind   DeployKind
	detail map[string]any
}

// WithDeployKind labels the app updates made under ctx -- a rollback goes
// through the same UpdateApp path as an ordinary edit, and only the caller
// knows which it is.
func WithDeployKind(ctx context.Context, kind DeployKind, detail map[string]any) context.Context {
	return context.WithValue(ctx, deployKindCtxKey{}, deployIntent{kind: kind, detail: detail})
}

// DeployKindFrom returns the label set by WithDeployKind, or fallback.
func DeployKindFrom(ctx context.Context, fallback DeployKind) (DeployKind, map[string]any) {
	if in, ok := ctx.Value(deployKindCtxKey{}).(deployIntent); ok && in.kind != "" {
		return in.kind, in.detail
	}
	return fallback, nil
}
