package domain

import "strings"

// AgentCard is an A2A Agent Card (protocol 0.3), what other agents and
// clients discover an agent by. The x-tantilium extension carries what the
// platform's gateways and UI need beyond the spec.
type AgentCard struct {
	ProtocolVersion    string                `json:"protocolVersion"`
	Name               string                `json:"name"`
	Description        string                `json:"description"`
	URL                string                `json:"url,omitempty"`
	PreferredTransport string                `json:"preferredTransport,omitempty"`
	Version            string                `json:"version"`
	Provider           CardProvider          `json:"provider"`
	Capabilities       CardCapabilities      `json:"capabilities"`
	DefaultInputModes  []string              `json:"defaultInputModes"`
	DefaultOutputModes []string              `json:"defaultOutputModes"`
	Skills             []CardSkill           `json:"skills"`
	SecuritySchemes    map[string]any        `json:"securitySchemes,omitempty"`
	Security           []map[string][]string `json:"security,omitempty"`
	Extension          CardExtension         `json:"x-tantilium"`
}

type CardProvider struct {
	Organization string `json:"organization"`
	URL          string `json:"url,omitempty"`
}

type CardCapabilities struct {
	Streaming         bool `json:"streaming"`
	PushNotifications bool `json:"pushNotifications"`
}

type CardSkill struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tags        []string `json:"tags,omitempty"`
	Examples    []string `json:"examples,omitempty"`
}

type CardExtension struct {
	ID         string      `json:"id"`
	Identity   string      `json:"identity"`
	Owner      string      `json:"owner"`
	Kind       string      `json:"kind"`
	Controller string      `json:"controller,omitempty"`
	Status     string      `json:"status"`
	Runtime    string      `json:"runtime"`
	Interface  string      `json:"interface"`
	Scope      []string    `json:"scope"`
	Autonomy   string      `json:"autonomy"`
	Model      Model       `json:"model"`
	Tools      []ToolGrant `json:"tools"`
	Delegates  []string    `json:"delegatesTo"`
	Digest     string      `json:"digest"`
}

// BuildCard makes the agent's card from its definition. endpoint is where
// its runtime serves it, if it serves A2A yet.
func BuildCard(d Definition, endpoint string) AgentCard {
	var tags []string
	tags = append(tags, d.Scope...)
	tags = append(tags, d.Autonomy)
	skill := CardSkill{ID: d.ID, Name: d.Name, Description: d.Purpose, Tags: tags}
	if d.UI.Example != "" {
		skill.Examples = []string{d.UI.Example}
	}
	card := AgentCard{
		ProtocolVersion:    "0.3.0",
		Name:               d.Name,
		Description:        d.Purpose,
		URL:                strings.TrimRight(endpoint, "/"),
		Version:            d.Version,
		Provider:           CardProvider{Organization: "Tantilium"},
		Capabilities:       CardCapabilities{Streaming: true},
		DefaultInputModes:  []string{"text/plain"},
		DefaultOutputModes: []string{"text/plain", "text/markdown"},
		Skills:             []CardSkill{skill},
		Extension: CardExtension{
			ID: d.ID, Identity: d.Identity(), Owner: d.Owner, Kind: d.Kind, Controller: d.Controller,
			Status: d.Status, Runtime: d.Runtime, Interface: d.Interface, Scope: d.Scope,
			Autonomy: d.Autonomy, Model: d.Model, Tools: d.Tools, Delegates: d.DelegatesTo, Digest: d.Digest,
		},
	}
	if card.URL != "" {
		card.PreferredTransport = "JSONRPC"
		card.SecuritySchemes = map[string]any{"bearer": map[string]string{"type": "http", "scheme": "bearer", "bearerFormat": "JWT"}}
		card.Security = []map[string][]string{{"bearer": {}}}
	}
	return card
}
