package application

import (
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// LocalServer is one OpenAI-compatible server the platform runs itself
// (vLLM, Ollama, Text Embeddings Inference).
type LocalServer struct {
	// Provider is how model references name the server: "local" for
	// LLM_LOCAL_BASE_URL, "local-<name>" for each LLM_LOCAL_SERVERS entry.
	Provider string
	// BaseURL includes /v1.
	BaseURL string
	// Key is sent as a bearer token when set.
	Key string
}

var localName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)

// IsLocal reports whether provider names a local server.
func IsLocal(provider string) bool {
	return provider == "local" || strings.HasPrefix(provider, "local-")
}

// LocalServersFromEnv reads the local servers:
//
//   - LLM_LOCAL_BASE_URL (key LLM_LOCAL_API_KEY) is provider "local".
//   - LLM_LOCAL_SERVERS lists more as name=url pairs, comma-separated, e.g.
//     "vllm=http://vllm:8000/v1,tei=http://tei:8080/v1". Each is provider
//     "local-<name>", with its key in LLM_LOCAL_<NAME>_API_KEY (upper case,
//     dashes as underscores).
//
// A key is sent only to its own server.
func LocalServersFromEnv(getenv func(string) string) ([]LocalServer, error) {
	var out []LocalServer
	if base := strings.TrimSpace(getenv("LLM_LOCAL_BASE_URL")); base != "" {
		if err := checkBaseURL(base); err != nil {
			return nil, fmt.Errorf("LLM_LOCAL_BASE_URL: %w", err)
		}
		out = append(out, LocalServer{Provider: "local", BaseURL: base, Key: strings.TrimSpace(getenv("LLM_LOCAL_API_KEY"))})
	}
	seen := map[string]bool{}
	for _, entry := range splitList(getenv("LLM_LOCAL_SERVERS")) {
		name, base, ok := strings.Cut(entry, "=")
		name, base = strings.TrimSpace(name), strings.TrimSpace(base)
		if !ok || base == "" {
			return nil, fmt.Errorf("LLM_LOCAL_SERVERS: %q is not name=url", entry)
		}
		if !localName.MatchString(name) {
			return nil, fmt.Errorf("LLM_LOCAL_SERVERS: name %q must be lower-case letters, digits and dashes (at most 32)", name)
		}
		if seen[name] {
			return nil, fmt.Errorf("LLM_LOCAL_SERVERS: %q is listed twice", name)
		}
		seen[name] = true
		if err := checkBaseURL(base); err != nil {
			return nil, fmt.Errorf("LLM_LOCAL_SERVERS: %s: %w", name, err)
		}
		keyVar := "LLM_LOCAL_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + "_API_KEY"
		out = append(out, LocalServer{Provider: "local-" + name, BaseURL: base, Key: strings.TrimSpace(getenv(keyVar))})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Provider < out[j].Provider })
	return out, nil
}

func checkBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%q is not an http(s) URL", raw)
	}
	return nil
}

// CheckLocal reports a route or allowed model on a local server that is not
// configured, so a typo fails at start-up and not on the first call.
func (r Routes) CheckLocal(servers []LocalServer) error {
	have := map[string]bool{}
	for _, s := range servers {
		have[s.Provider] = true
	}
	var missing []string
	for ref := range r.pinned {
		p, _ := splitProvider(ref)
		if IsLocal(p) && !have[p] {
			missing = append(missing, ref)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	sort.Strings(missing)
	return fmt.Errorf("no local server for %s: set LLM_LOCAL_BASE_URL for local/*, or add the name to LLM_LOCAL_SERVERS for local-<name>/*", strings.Join(missing, ", "))
}

func splitProvider(ref string) (string, string) {
	p, m, _ := strings.Cut(ref, "/")
	return p, m
}
