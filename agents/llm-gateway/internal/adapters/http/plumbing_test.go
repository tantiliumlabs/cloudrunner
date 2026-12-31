package http

import (
	"strings"
	"testing"
)

func TestEstimateTokensCountsFilesAsFiles(t *testing.T) {
	text := `{"messages":[{"role":"user","content":"` + strings.Repeat("word ", 800) + `"}]}`
	if got := estimateTokens([]byte(text), 100); got < 1000 || got > 1200 {
		t.Fatalf("text: %d", got)
	}
	doc := func(n int) []byte {
		return []byte(`{"messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data": "` +
			strings.Repeat("QUJD", n/4) + `"}},{"type":"text","text":"Critique"}]}]}`)
	}
	if got := estimateTokens(doc(400_000), 100); got < 10_000 || got > 10_300 {
		t.Fatalf("400 KB of base64: %d", got)
	}
	if got := estimateTokens(doc(20<<20), 100); got > 101_000 {
		t.Fatalf("20 MB of base64: %d", got)
	}
	// A "data" string that is not a file still counts as text.
	tool := []byte(`{"input":{"data":"` + strings.Repeat("a b ", 1000) + `"}}`)
	if got := estimateTokens(tool, 100); got < 1000 {
		t.Fatalf("text in a data field: %d", got)
	}
	for _, odd := range []string{`{"data"`, `{"data":"`, `{"data":"abc`, `{"data":{"data":"x"}}`} {
		estimateTokens([]byte(odd), 0) // must end, not loop or panic
	}
}
