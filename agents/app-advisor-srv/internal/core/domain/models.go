package domain

import (
	"time"

	"github.com/uptrace/bun"
)

// ─── Domain Type Enum ─────────────────────────────────────────────────────────

type DomainType string

const (
	DomainEcommerce    DomainType = "ecommerce"
	DomainMLTraining   DomainType = "ml_training"
	DomainAPIService   DomainType = "api_service"
	DomainDataPipeline DomainType = "data_pipeline"
	DomainAuth         DomainType = "auth"
	DomainAnalytics    DomainType = "analytics"
	DomainGeneric      DomainType = "generic"
)

// ─── Enums ────────────────────────────────────────────────────────────────────

type AdviceCategory string

const (
	AdviceCategoryScaling     AdviceCategory = "scaling"
	AdviceCategoryReliability AdviceCategory = "reliability"
	AdviceCategoryPerformance AdviceCategory = "performance"
	AdviceCategoryCost        AdviceCategory = "cost"
	AdviceCategorySecurity    AdviceCategory = "security"
	AdviceCategoryDomainSpec  AdviceCategory = "domain_specific"
)

type AdvicePriority string

const (
	AdvicePriorityLow      AdvicePriority = "low"
	AdvicePriorityMedium   AdvicePriority = "medium"
	AdvicePriorityHigh     AdvicePriority = "high"
	AdvicePriorityCritical AdvicePriority = "critical"
)

type AdviceMode string

const (
	AdviceModeProactive       AdviceMode = "proactive"
	AdviceModeQuery           AdviceMode = "query"
	AdviceModeValidation      AdviceMode = "validation"
	AdviceModeTroubleshooting AdviceMode = "troubleshooting"
)

type AdviceStatus string

const (
	AdviceStatusActive      AdviceStatus = "active"
	AdviceStatusDismissed   AdviceStatus = "dismissed"
	AdviceStatusImplemented AdviceStatus = "implemented"
)

// ─── AppProfile ───────────────────────────────────────────────────────────────

// AppProfile stores the domain context for an application discovered in a vCluster.
// ClassifiedBy tracks whether this was auto-detected ("heuristic", "claude", "annotation")
// or manually set ("user"). User-set profiles are never overwritten by auto-discovery.
type AppProfile struct {
	bun.BaseModel `bun:"table:app_profiles,alias:ap"`

	AppID               string     `bun:"app_id,pk"            json:"app_id"`
	AppName             string     `bun:"app_name,notnull"     json:"app_name"`
	Namespace           string     `bun:"namespace,notnull"    json:"namespace"`
	Kind                string     `bun:"kind,notnull"         json:"kind"` // Deployment|StatefulSet|Job
	DomainType          DomainType `bun:"domain_type,notnull"  json:"domain_type"`
	BusinessDescription string     `bun:"business_description" json:"business_description"`
	Priorities          []string   `bun:"priorities,array"     json:"priorities"`
	SLATargetMs         int        `bun:"sla_target_ms"        json:"sla_target_ms"`
	PeakTrafficPattern  string     `bun:"peak_traffic_pattern" json:"peak_traffic_pattern"`
	ClassifiedBy        string     `bun:"classified_by"        json:"classified_by"` // heuristic|claude|annotation|user
	ClassificationConf  float32    `bun:"classification_conf"  json:"classification_conf"`
	CreatedAt           time.Time  `bun:"created_at,notnull"   json:"created_at"`
	UpdatedAt           time.Time  `bun:"updated_at,notnull"   json:"updated_at"`
}

// ─── AppAdvice ────────────────────────────────────────────────────────────────

type AppAdvice struct {
	bun.BaseModel `bun:"table:app_advice,alias:aa"`

	ID            string         `bun:"id,pk"               json:"id"`
	AppID         string         `bun:"app_id,notnull"      json:"app_id"`
	Mode          AdviceMode     `bun:"mode,notnull"        json:"mode"`
	Category      AdviceCategory `bun:"category,notnull"    json:"category"`
	Priority      AdvicePriority `bun:"priority,notnull"    json:"priority"`
	Title         string         `bun:"title,notnull"       json:"title"`
	Description   string         `bun:"description"         json:"description"`
	DomainContext string         `bun:"domain_context"      json:"domain_context"` // why it matters for this domain
	Impact        string         `bun:"impact"              json:"impact"`
	Action        string         `bun:"action"              json:"action"` // kubectl command or config snippet
	RiskScore     float64        `bun:"risk_score"          json:"risk_score"`
	Status        AdviceStatus   `bun:"status,notnull"      json:"status"`
	GeneratedAt   time.Time      `bun:"generated_at,notnull" json:"generated_at"`
	CreatedAt     time.Time      `bun:"created_at,notnull"  json:"created_at"`
}

// ─── AdvisorSession ───────────────────────────────────────────────────────────

type AdvisorSession struct {
	bun.BaseModel `bun:"table:sessions,alias:s"`

	ID         string     `bun:"id,pk"          json:"id"`
	AppID      string     `bun:"app_id,notnull" json:"app_id"`
	Mode       AdviceMode `bun:"mode,notnull"   json:"mode"`
	CreatedAt  time.Time  `bun:"created_at"     json:"created_at"`
	FinishedAt *time.Time `bun:"finished_at,nullzero" json:"finished_at,omitempty"`
}

type SessionMessage struct {
	bun.BaseModel `bun:"table:session_messages,alias:sm"`

	ID        string    `bun:"id,pk"           json:"id"`
	SessionID string    `bun:"session_id"      json:"session_id"`
	Role      string    `bun:"role,notnull"    json:"role"` // user | assistant
	Content   string    `bun:"content,notnull" json:"content"`
	CreatedAt time.Time `bun:"created_at"      json:"created_at"`
}

// ─── DiscoveredApp ────────────────────────────────────────────────────────────

// DiscoveredApp is a transient struct built from K8s API data during the discovery loop.
// It is not persisted directly — it is used to create or update AppProfile entries.
type DiscoveredApp struct {
	Name               string
	Namespace          string
	Kind               string // Deployment | StatefulSet | Job | CronJob
	Image              string // primary container image
	Labels             map[string]string
	Annotations        map[string]string
	EnvVarKeys         []string // env var names ONLY — never values (security)
	ServicePorts       []int32
	HasPVC             bool
	Replicas           int32
	ClassifiedDomain   DomainType
	ClassificationConf float32
	ClassifiedBy       string // heuristic | claude | annotation
}

// ─── AppLiveData ──────────────────────────────────────────────────────────────

// AppLiveData is assembled by the live fetcher and passed to Claude for context.
// It is not persisted.
type AppLiveData struct {
	AppID     string         `json:"app_id"`
	Namespace string         `json:"namespace"`
	Metrics   map[string]any `json:"metrics"`
	Events    []string       `json:"events"`
	PodStatus []PodSummary   `json:"pod_status"`
	FetchedAt time.Time      `json:"fetched_at"`
}

type PodSummary struct {
	Name         string `json:"name"`
	Phase        string `json:"phase"`
	Ready        bool   `json:"ready"`
	RestartCount int32  `json:"restart_count"`
	CPUMillis    int64  `json:"cpu_millis,omitempty"`
	MemoryMiB    int64  `json:"memory_mib,omitempty"`
}
