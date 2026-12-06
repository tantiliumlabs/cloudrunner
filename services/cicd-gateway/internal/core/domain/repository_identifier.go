package domain

import "strings"

// NormalizeRepository reduces a repository identifier to the bare
// "owner/repo" form GitHub/GitLab webhook payloads use
// (repository.full_name / project.path_with_namespace), regardless of how
// it was entered when the Pipeline was registered. Confirmed live: users
// naturally paste the full URL from their browser's address bar (e.g.
// "https://github.com/org/repo") even though the field is meant to hold
// "org/repo" -- an exact-match lookup against that would never link a
// single real webhook delivery to its pipeline. Applied both when storing
// a Pipeline (so new/edited rows are clean) and when matching an incoming
// webhook against existing rows (so already-stored full-URL values, from
// before this normalization existed, still match without needing a data
// migration).
func NormalizeRepository(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, "/")
	s = strings.TrimSuffix(s, ".git")
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	for _, host := range []string{"www.github.com/", "github.com/", "www.gitlab.com/", "gitlab.com/"} {
		if idx := strings.Index(s, host); idx >= 0 {
			s = s[idx+len(host):]
			break
		}
	}
	// SSH form: git@github.com:org/repo
	if strings.HasPrefix(s, "git@") {
		if idx := strings.Index(s, ":"); idx >= 0 {
			s = s[idx+1:]
		}
	}
	return s
}
