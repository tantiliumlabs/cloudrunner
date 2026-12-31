package application

import (
	"strings"
	"testing"
)

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestLocalServersFromEnv(t *testing.T) {
	got, err := LocalServersFromEnv(envOf(map[string]string{
		"LLM_LOCAL_BASE_URL":        "http://ollama:11434/v1",
		"LLM_LOCAL_API_KEY":         "k0",
		"LLM_LOCAL_SERVERS":         " vllm=http://vllm:8000/v1 , tei-cpu=https://tei:8080/v1",
		"LLM_LOCAL_VLLM_API_KEY":    "k1",
		"LLM_LOCAL_TEI_CPU_API_KEY": "k2",
		"LLM_LOCAL_UNUSED_API_KEY":  "k3",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := []LocalServer{
		{Provider: "local", BaseURL: "http://ollama:11434/v1", Key: "k0"},
		{Provider: "local-tei-cpu", BaseURL: "https://tei:8080/v1", Key: "k2"},
		{Provider: "local-vllm", BaseURL: "http://vllm:8000/v1", Key: "k1"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("server %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestLocalServersFromEnv_Rejects(t *testing.T) {
	for _, servers := range []string{
		"vllm",             // no URL
		"VLLM=http://v/v1", // upper case
		"-x=http://v/v1",   // leading dash
		"a=http://v/v1,a=http://w/v1",
		"a=ftp://v/v1",
		"a=vllm:8000",
	} {
		if _, err := LocalServersFromEnv(envOf(map[string]string{"LLM_LOCAL_SERVERS": servers})); err == nil {
			t.Errorf("%q: want an error", servers)
		}
	}
	if _, err := LocalServersFromEnv(envOf(map[string]string{"LLM_LOCAL_BASE_URL": "not a url"})); err == nil {
		t.Error("bad LLM_LOCAL_BASE_URL: want an error")
	}
}

func TestRoutesCheckLocal(t *testing.T) {
	r, err := RoutesFromEnv(envOf(map[string]string{
		"LLM_TIER_FAST":      "local-vllm/qwen",
		"LLM_TIER_EMBED":     "local-tei/bge-m3",
		"LLM_ALLOWED_MODELS": "local/llama",
	}))
	if err != nil {
		t.Fatal(err)
	}
	err = r.CheckLocal([]LocalServer{{Provider: "local-vllm"}})
	if err == nil || !strings.Contains(err.Error(), "local-tei/bge-m3") || !strings.Contains(err.Error(), "local/llama") || strings.Contains(err.Error(), "qwen") {
		t.Fatalf("got %v", err)
	}
	if err := r.CheckLocal([]LocalServer{{Provider: "local"}, {Provider: "local-vllm"}, {Provider: "local-tei"}}); err != nil {
		t.Fatal(err)
	}
}

func TestPricesLocalServersFree(t *testing.T) {
	p, err := ParsePrices(`{"local-gpu/*":{"input":0.2,"output":0.4}}`)
	if err != nil {
		t.Fatal(err)
	}
	if pr, ok := p.Lookup("local-tei/bge-m3"); !ok || pr != (Price{}) {
		t.Fatalf("local-tei: %+v %v", pr, ok)
	}
	if pr, ok := p.Lookup("local-gpu/llama"); !ok || pr.Input != 0.2 {
		t.Fatalf("local-gpu priced on its own: %+v %v", pr, ok)
	}
	if _, ok := p.Lookup("openai/unknown"); ok {
		t.Fatal("openai/unknown has no price")
	}
}
