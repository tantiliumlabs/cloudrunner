package application

import (
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/llm"
)

// Aliases callers use instead of model names.
const (
	AliasFast     = "fast"
	AliasStandard = "standard"
	AliasDeep     = "deep"
	AliasEmbed    = "embed"
	AliasRerank   = "rerank"
)

// opOf is the operation an alias serves; chat aliases are not listed.
var opOf = map[string]domain.Operation{AliasEmbed: domain.OpEmbeddings, AliasRerank: domain.OpRerank}

// aliasOp is the operation an alias serves.
func aliasOp(alias string) domain.Operation {
	if op, ok := opOf[alias]; ok {
		return op
	}
	return domain.OpChat
}

// Routes maps each alias to an ordered list of provider/model references:
// the first is the primary, the rest are fallbacks.
type Routes struct {
	aliases map[string][]string
	// pinned are references a caller may name directly: every model in an
	// alias list plus LLM_ALLOWED_MODELS.
	pinned map[string]bool
}

// RoutesFromEnv reads LLM_TIER_FAST, LLM_TIER_STANDARD, LLM_TIER_DEEP,
// LLM_TIER_EMBED and LLM_TIER_RERANK (comma-separated provider/model lists)
// and LLM_ALLOWED_MODELS (extra references callers may pin). Chat aliases
// left unset use llm.DefaultTiers; embed and rerank have no default. Rerank
// models run on the platform's own Text Embeddings Inference servers, so
// LLM_TIER_RERANK takes local providers only.
func RoutesFromEnv(getenv func(string) string) (Routes, error) {
	cfg := llm.ConfigFromEnv(getenv, nil)
	r := Routes{aliases: map[string][]string{}, pinned: map[string]bool{}}
	for t, refs := range llm.DefaultTiers {
		r.aliases[string(t)] = refs
	}
	for t, refs := range cfg.Tiers {
		r.aliases[string(t)] = refs
	}
	if refs := splitList(getenv("LLM_TIER_EMBED")); len(refs) > 0 {
		r.aliases[AliasEmbed] = refs
	}
	if refs := splitList(getenv("LLM_TIER_RERANK")); len(refs) > 0 {
		r.aliases[AliasRerank] = refs
	}
	for alias, refs := range r.aliases {
		norm := make([]string, len(refs))
		for i, ref := range refs {
			p, m := llm.SplitRef(ref)
			if m == "" {
				return Routes{}, fmt.Errorf("LLM_TIER_%s: %q has no model", strings.ToUpper(alias), ref)
			}
			if !knownProvider(p) {
				return Routes{}, fmt.Errorf("LLM_TIER_%s: unknown provider %q (want anthropic, openai, local or local-<name>)", strings.ToUpper(alias), p)
			}
			if alias == AliasEmbed && p == "anthropic" {
				return Routes{}, fmt.Errorf("LLM_TIER_EMBED: anthropic has no embedding models")
			}
			if alias == AliasRerank && !IsLocal(p) {
				return Routes{}, fmt.Errorf("LLM_TIER_RERANK: %q is not a local server: rerank models run on Text Embeddings Inference (local-<name>)", ref)
			}
			norm[i] = p + "/" + m
			r.pinned[norm[i]] = true
		}
		r.aliases[alias] = norm
	}
	for _, ref := range splitList(getenv("LLM_ALLOWED_MODELS")) {
		p, m := llm.SplitRef(ref)
		if m == "" || !knownProvider(p) {
			return Routes{}, fmt.Errorf("LLM_ALLOWED_MODELS: bad reference %q", ref)
		}
		r.pinned[p+"/"+m] = true
	}
	return r, nil
}

func knownProvider(p string) bool { return p == "anthropic" || p == "openai" || IsLocal(p) }

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Resolve turns what a caller asked for into the alias it counts against and
// the references to try in order. An empty model means the operation's
// default alias. A pinned reference is tried alone and counts against the
// first alias that lists it.
func (r Routes) Resolve(op domain.Operation, model string) (alias string, refs []string, err error) {
	model = strings.TrimSpace(model)
	if model == "" {
		switch op {
		case domain.OpEmbeddings:
			model = AliasEmbed
		case domain.OpRerank:
			model = AliasRerank
		default:
			model = AliasStandard
		}
	}
	if refs, ok := r.aliases[model]; ok {
		if aliasOp(model) != op {
			return "", nil, r.unknown(op, model)
		}
		return model, refs, nil
	}
	p, m := llm.SplitRef(model)
	ref := p + "/" + m
	if !r.pinned[ref] {
		return "", nil, r.unknown(op, model)
	}
	// A pinned model serves only its own alias's operation; one listed only
	// in LLM_ALLOWED_MODELS serves chat or embeddings, never rerank.
	alias = r.aliasOf(ref)
	switch {
	case op == domain.OpEmbeddings && p == "anthropic",
		alias != ref && aliasOp(alias) != op,
		alias == ref && op == domain.OpRerank:
		return "", nil, r.unknown(op, model)
	}
	return alias, []string{ref}, nil
}

func (r Routes) aliasOf(ref string) string {
	for _, a := range []string{AliasStandard, AliasFast, AliasDeep, AliasEmbed, AliasRerank} {
		for _, x := range r.aliases[a] {
			if x == ref {
				return a
			}
		}
	}
	return ref
}

func (r Routes) unknown(op domain.Operation, model string) error {
	want := "fast, standard or deep"
	switch op {
	case domain.OpEmbeddings:
		want = "embed"
	case domain.OpRerank:
		want = "rerank"
	}
	return &domain.UserError{Status: http.StatusBadRequest, Type: "invalid_request_error",
		Msg: fmt.Sprintf("model %q is not available here: ask for an alias (%s)", model, want), Err: domain.ErrUnknownModel}
}

// Alias is one alias and its models, for GET /v1/models.
type Alias struct {
	Name   string
	Models []string
}

// List returns the aliases in a stable order.
func (r Routes) List() []Alias {
	out := make([]Alias, 0, len(r.aliases))
	for name, refs := range r.aliases {
		out = append(out, Alias{Name: name, Models: append([]string(nil), refs...)})
	}
	order := map[string]int{AliasFast: 0, AliasStandard: 1, AliasDeep: 2, AliasEmbed: 3, AliasRerank: 4}
	sort.Slice(out, func(i, j int) bool { return order[out[i].Name] < order[out[j].Name] })
	return out
}

// Refs is every model reference the gateway may call.
func (r Routes) Refs() []string {
	out := make([]string, 0, len(r.pinned))
	for ref := range r.pinned {
		out = append(out, ref)
	}
	sort.Strings(out)
	return out
}
