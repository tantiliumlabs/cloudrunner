package dto

import "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"

type CreateAppRequest struct {
	Name         string `json:"name" validate:"required"`
	Cluster      string `json:"cluster" validate:"required"`
	CloudSpaceID string `json:"cloud_space_id" validate:"required"`
	SourceType   string `json:"source_type"`
	Repository   string `json:"repository"`
	Branch       string `json:"branch"`
	Registry     string `json:"registry"`
	ImageName    string `json:"image_name"`
	ImageTag     string `json:"image_tag"`
	// RegistryUsername/RegistryPassword are deliberately NOT stored on
	// models.App -- that gets persisted wholesale to Postgres JSONB
	// columns (postgres/app_repository.go), and credentials must never
	// land in the DB. They're threaded through as a separate
	// *ports.RegistryCredentials parameter instead (see AppHandler.CreateApp).
	RegistryUsername   string `json:"registry_username,omitempty"`
	RegistryPassword   string `json:"registry_password,omitempty"`
	DeploymentStrategy string `json:"deployment_strategy"`

	// TenantCRName pins this app to one specific Tenant CR (by its
	// Kubernetes object name) when a CloudSpace owns more than one vCluster
	// -- empty means "resolve any Ready vCluster for CloudSpaceID", the
	// pre-existing behavior, kept for backward compatibility.
	TenantCRName string `json:"tenant_cr_name,omitempty"`

	// Configuration and DeploymentStrategyConfig let a caller (the wizard)
	// fully specify a new app in one atomic call instead of creating it
	// bare and following up with separate PUT /config, PUT
	// /deployment-strategy, and POST /scale calls -- that sequence used to
	// race UpdateApp's "cannot update while creating" guard, since a
	// freshly created app is almost always still Creating milliseconds
	// later when those follow-up calls fired. Both are optional: an
	// omitted Configuration falls back to the same Port:80 default this
	// endpoint always used; an omitted strategy config leaves the chosen
	// strategy type with zero-value config (matching pre-existing
	// behavior for callers that never set it).
	Configuration            *models.Configuration  `json:"configuration,omitempty"`
	DeploymentStrategyConfig map[string]interface{} `json:"deployment_strategy_config,omitempty"`

	// Kind is what the app runs as (web, worker, cron, job, job-on-deploy);
	// empty means web, as before. Workload holds a background service's run
	// settings. Both are fixed or changed only at creation and through PUT
	// /apps/{id}/workload; the update endpoints here ignore them.
	Kind     string           `json:"kind,omitempty"`
	Workload *models.Workload `json:"workload,omitempty"`
}

type ScaleRequest struct {
	Replicas int `json:"replicas" validate:"required,min=0"`
}

type RollbackRequest struct {
	Revision int    `json:"revision" validate:"required"`
	Notes    string `json:"notes"`
}

type UpdateStrategyRequest struct {
	Type   string                 `json:"type"`
	Config map[string]interface{} `json:"config"`
}

type UpdateDomainRequest struct {
	DomainType          string `json:"domain_type" validate:"required"`
	BusinessDescription string `json:"business_description"`
}
