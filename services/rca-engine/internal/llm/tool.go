package llm

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/invopop/jsonschema"
)

// Effect classifies what running a tool can change. The policy gate decides
// on it: read-only tools run freely, the others need permission.
type Effect int

const (
	EffectReadOnly   Effect = iota // reads state, changes nothing
	EffectWrite                    // changes platform or cluster state
	EffectSideEffect               // reaches outside the platform (messages, tickets)
)

func (e Effect) String() string {
	switch e {
	case EffectWrite:
		return "write"
	case EffectSideEffect:
		return "side_effect"
	default:
		return "read_only"
	}
}

// ToolOutput is what a tool returns to the model.
type ToolOutput struct {
	Content string
	IsError bool
}

// Tool is a provider-neutral tool.
type Tool interface {
	Spec() ToolSpec
	Effect() Effect
	Call(ctx context.Context, input json.RawMessage) ToolOutput
}

// reflector matches the Anthropic SDK tool runner's settings, so schemas are
// unchanged for tools moved off it: no extra properties, required from the
// `jsonschema:"required"` tag, everything inlined.
var reflector = jsonschema.Reflector{
	AllowAdditionalProperties:  false,
	RequiredFromJSONSchemaTags: true,
	DoNotReference:             true,
}

// SchemaFor reflects the JSON Schema of T's input object.
func SchemaFor[T any]() (json.RawMessage, error) {
	var zero T
	raw, err := json.Marshal(reflector.Reflect(zero))
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	// Meta keywords mean nothing to a model and some providers reject them.
	delete(m, "$schema")
	delete(m, "$id")
	if _, ok := m["properties"]; !ok {
		m["properties"] = map[string]any{}
	}
	return json.Marshal(m)
}

// EmptySchema is the schema of a tool that takes no input.
var EmptySchema = json.RawMessage(`{"type":"object","properties":{}}`)

type funcTool struct {
	spec   ToolSpec
	effect Effect
	call   func(ctx context.Context, input json.RawMessage) (string, error)
}

func (t *funcTool) Spec() ToolSpec { return t.spec }
func (t *funcTool) Effect() Effect { return t.effect }
func (t *funcTool) Call(ctx context.Context, input json.RawMessage) ToolOutput {
	out, err := t.call(ctx, input)
	if err != nil {
		return ToolOutput{Content: "error: " + err.Error(), IsError: true}
	}
	return ToolOutput{Content: out}
}

// NewTool builds a read-only tool whose input schema is reflected from T. A
// returned error becomes an error result the model can see and react to.
func NewTool[T any](name, description string, fn func(ctx context.Context, in T) (string, error)) (Tool, error) {
	schema, err := SchemaFor[T]()
	if err != nil {
		return nil, fmt.Errorf("tool %s: schema: %w", name, err)
	}
	return &funcTool{
		spec: ToolSpec{Name: name, Description: description, Schema: schema},
		call: func(ctx context.Context, input json.RawMessage) (string, error) {
			var in T
			if len(input) > 0 && string(input) != "null" {
				if err := json.Unmarshal(input, &in); err != nil {
					return "", fmt.Errorf("invalid input for %s: %w", name, err)
				}
			}
			return fn(ctx, in)
		},
	}, nil
}

// NewRawTool builds a read-only tool from an explicit schema and a handler
// that takes the raw JSON input.
func NewRawTool(name, description string, schema json.RawMessage, fn func(ctx context.Context, input json.RawMessage) (string, error)) Tool {
	return &funcTool{spec: ToolSpec{Name: name, Description: description, Schema: schema}, call: fn}
}

type effectTool struct {
	Tool
	effect Effect
}

func (t effectTool) Effect() Effect { return t.effect }

// WithEffect returns t reclassified as e.
func WithEffect(t Tool, e Effect) Tool {
	return effectTool{Tool: t, effect: e}
}

// Specs returns the specs of tools, in order.
func Specs(tools []Tool) []ToolSpec {
	out := make([]ToolSpec, len(tools))
	for i, t := range tools {
		out[i] = t.Spec()
	}
	return out
}
