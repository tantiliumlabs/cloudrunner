package domain

import (
	"path"
	"strings"
)

// PlatformTenantID owns the pipelines that build the platform's own
// services. It is never a real tenant's ID: tenants can't create
// pipelines under it (see PipelineService.CreatePipeline), and its
// webhooks are verified with the platform GitHub App's secret.
const PlatformTenantID = "platform"

// ChangeSet is the set of files a push changed. Known=false means the
// event didn't say (branch created, forced push, truncated commit list),
// in which case every path filter matches: building too much is
// recoverable, silently not building a changed service is not.
type ChangeSet struct {
	Files []string
	Known bool
}

// MatchesChanges reports whether a push with these changes should trigger
// this pipeline.
func (p *Pipeline) MatchesChanges(c ChangeSet) bool {
	if len(p.Paths) == 0 || !c.Known {
		return true
	}
	for _, f := range c.Files {
		for _, pattern := range p.Paths {
			if MatchPath(pattern, f) {
				return true
			}
		}
	}
	return false
}

// ValidPathPattern reports whether pattern is a usable repository-relative
// glob.
func ValidPathPattern(pattern string) bool {
	if pattern == "" || strings.HasPrefix(pattern, "/") {
		return false
	}
	for _, seg := range strings.Split(pattern, "/") {
		if seg == "**" {
			continue
		}
		if _, err := path.Match(seg, ""); err != nil {
			return false
		}
	}
	return true
}

// MatchPath matches a slash-separated file path against a glob in which
// each segment follows path.Match and a "**" segment matches zero or more
// whole segments ("svc/**" matches everything under svc/).
func MatchPath(pattern, file string) bool {
	return matchSegments(strings.Split(pattern, "/"), strings.Split(file, "/"))
}

func matchSegments(pat, name []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			rest := pat[1:]
			for i := 0; i <= len(name); i++ {
				if matchSegments(rest, name[i:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		if ok, err := path.Match(pat[0], name[0]); err != nil || !ok {
			return false
		}
		pat, name = pat[1:], name[1:]
	}
	return len(name) == 0
}

// TriggersOnEvent reports whether the pipeline opted in to runs for event
// (TriggerEvents). Push is always on for argo pipelines; other events,
// such as pull_request, must be listed.
func (p *Pipeline) TriggersOnEvent(event string) bool {
	if event == string(TriggerPush) {
		return true
	}
	for _, e := range p.TriggerEvents {
		if e == event {
			return true
		}
	}
	return false
}
