package models

import "time"

// GitHubInstallation links a tenant to one installation of the Tantilium
// GitHub App (one GitHub user or organisation account). Only the
// installation ID is stored: access tokens are minted from the app's
// private key on demand and never persisted.
type GitHubInstallation struct {
	TenantID         string    `json:"-"`
	InstallationID   int64     `json:"installation_id"`
	AccountLogin     string    `json:"account_login"`
	AccountType      string    `json:"account_type"` // "User" or "Organization"
	ConnectedBy      string    `json:"-"`
	ConnectedByEmail string    `json:"connected_by_email"`
	ConnectedAt      time.Time `json:"connected_at"`
}

// GitHubAccount is an installation as GitHub reports it to the user who
// can access it.
type GitHubAccount struct {
	InstallationID int64
	Login          string
	Type           string
}

type GitHubRepo struct {
	FullName       string `json:"full_name"`
	Private        bool   `json:"private"`
	DefaultBranch  string `json:"default_branch"`
	InstallationID int64  `json:"installation_id"`
}

type GitHubBranch struct {
	Name      string `json:"name"`
	Protected bool   `json:"protected"`
}

// RepoEvidence points at the line of a file a detection rests on.
type RepoEvidence struct {
	File string `json:"file"`
	Line int    `json:"line,omitempty"`
	URL  string `json:"url"`
}

// RepoDetection is a best guess at how a repository runs, read from its
// files. Builds need a Dockerfile today; Dockerfile false tells the wizard
// to explain that rather than start a build that cannot succeed.
type RepoDetection struct {
	Runtime    string         `json:"runtime,omitempty"`
	Framework  string         `json:"framework,omitempty"`
	StartHint  string         `json:"start_hint,omitempty"`
	PortHint   int            `json:"port_hint,omitempty"`
	Dockerfile bool           `json:"dockerfile"`
	Evidence   []RepoEvidence `json:"evidence"`
}
