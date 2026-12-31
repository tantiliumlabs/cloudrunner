package entity

import "time"

// NodeGroup is a cloud provider's group of identical, scalable instances
// backing a cluster's nodes: an AWS Auto Scaling group, a GCP managed
// instance group or an Azure VM scale set. Provider-neutral so one UI
// serves all three.
type NodeGroup struct {
	ID       string   `json:"id"` // provider's own name/ID, unique per cluster
	Name     string   `json:"name"`
	Provider string   `json:"provider"` // aws | gcp | azure
	Region   string   `json:"region"`
	Zones    []string `json:"zones"`

	Min     int `json:"min"`
	Max     int `json:"max"`
	Desired int `json:"desired"`
	Current int `json:"current"` // instances in service

	InstanceTypes []string     `json:"instance_types"` // read-only in v1
	CapacityMix   *CapacityMix `json:"capacity_mix,omitempty"`

	// AutoscalerManaged: cluster-autoscaler (or similar) owns desired; a
	// manual desired change is overridden on its next loop.
	AutoscalerManaged bool `json:"autoscaler_managed"`
	// TerraformManaged: created by Terraform; fields it doesn't ignore are
	// put back on the next apply.
	TerraformManaged bool `json:"terraform_managed"`

	// NoLimits: the cloud keeps no min or max for the group (an AKS or GKE
	// pool without autoscaling). Max is then this service's own ceiling.
	NoLimits bool `json:"no_limits,omitempty"`

	// Protected: the group can't be resized from here at all (for example
	// the dev database group, where desired 0 terminates the Postgres
	// node). ProtectedReason says why, for the page.
	Protected       bool   `json:"protected"`
	ProtectedReason string `json:"protected_reason,omitempty"`
	// LimitsManagedBy names what owns min and max (for example
	// "night-mode", whose Lambdas reset them every evening and morning).
	// Those two are read-only here; desired can still change.
	LimitsManagedBy string `json:"limits_managed_by,omitempty"`

	Instances []NodeGroupInstance `json:"instances"`
	Activity  []ScalingActivity   `json:"activity,omitempty"`

	// Raw provider details worth showing (launch template, health check,
	// ...). Display only.
	Details map[string]any `json:"details,omitempty"`
}

// CapacityMix is a group's on-demand/spot split.
type CapacityMix struct {
	OnDemandBase       int    `json:"on_demand_base"`
	OnDemandPercentage int    `json:"on_demand_percentage"` // above the base
	SpotStrategy       string `json:"spot_strategy,omitempty"`
}

// NodeGroupInstance is one instance in a group.
type NodeGroupInstance struct {
	ID           string `json:"id"`
	InstanceType string `json:"instance_type"`
	Zone         string `json:"zone"`
	State        string `json:"state"`  // provider lifecycle state
	Health       string `json:"health"` // Healthy | Unhealthy | ...
	CapacityType string `json:"capacity_type,omitempty"`
	NodeName     string `json:"node_name,omitempty"` // matching Kubernetes node, when known
}

// ScalingActivity is one recent scaling event.
type ScalingActivity struct {
	Time        time.Time `json:"time"`
	Status      string    `json:"status"`
	Description string    `json:"description"`
	Cause       string    `json:"cause,omitempty"`
}

// SizeChange is a requested min/max/desired change; nil leaves a value as
// it is.
type SizeChange struct {
	Min     *int `json:"min,omitempty"`
	Max     *int `json:"max,omitempty"`
	Desired *int `json:"desired,omitempty"`
}
