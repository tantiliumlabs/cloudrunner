package runner

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// searchDocsTool is the knowledge service's search tool; through MCP its
// name gets the server's prefix (knowledge__search_docs).
const searchDocsTool = "search_docs"

// maxChatSources caps the passages one search reports to the client.
const maxChatSources = 10

// A passage header in search_docs' result (knowledge-service mcp.FormatSearch):
//
//	[1] Title › Heading
//	source: docs · updated 2026-12-20 · document_id: 0b5e…
//	url: https://…
var (
	passageHead = regexp.MustCompile(`^\[(\d+)\] (.+)$`)
	passageMeta = regexp.MustCompile(`^source: (\S+) · updated (\S+) · document_id: (\S+)$`)
)

// parseSearchSources reads the passages out of a search_docs result. A line
// counts as a passage header only when the metadata line follows it, so a
// "[n]" inside passage text is not taken for one. Text from the result is
// untrusted: only plain fields go to the client, and only web URLs.
func parseSearchSources(result string) []ChatSource {
	lines := strings.Split(result, "\n")
	var out []ChatSource
	for i := 0; i+1 < len(lines) && len(out) < maxChatSources; i++ {
		head := passageHead.FindStringSubmatch(lines[i])
		if head == nil {
			continue
		}
		meta := passageMeta.FindStringSubmatch(lines[i+1])
		if meta == nil {
			continue
		}
		n, err := strconv.Atoi(head[1])
		if err != nil || n <= 0 {
			continue
		}
		title, heading, _ := strings.Cut(head[2], " › ")
		s := ChatSource{
			N:          n,
			Title:      clip(strings.TrimSpace(title), 200),
			Heading:    clip(strings.TrimSpace(heading), 200),
			Source:     clip(meta[1], 40),
			Updated:    clip(meta[2], 20),
			DocumentID: clip(meta[3], 100),
		}
		if i+2 < len(lines) {
			if u, ok := strings.CutPrefix(lines[i+2], "url: "); ok && webURL(u) {
				s.URL = u
			}
		}
		out = append(out, s)
		i++
	}
	return out
}

func webURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && len(raw) <= 2048
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
