package services

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// ErrLogQueryInvalid wraps a request the caller must fix.
var ErrLogQueryInvalid = errors.New("invalid log search")

const (
	logsDefaultLimit = 200
	logsMaxLimit     = 500
	logsMaxText      = 200
	logsMaxLine      = 8 << 10
	// logsConcurrent caps searches in flight: tenants share one Loki with
	// the platform, and a search over days reads a lot.
	logsConcurrent  = 4
	logsTimeout     = 20 * time.Second
	logsUnavailable = "Logs aren't available right now. Try again in a few minutes."
)

var logRanges = map[string]time.Duration{
	"15m": 15 * time.Minute,
	"1h":  time.Hour,
	"6h":  6 * time.Hour,
	"24h": 24 * time.Hour,
	"3d":  72 * time.Hour,
}

// Pods in an environment's host namespace. vcluster names a tenant's pods
// <pod>-x-<namespace>-x-<vcluster>; a name over 63 characters is cut to 52 and
// given a hash. The vCluster's own control plane (vc-<name>-0) has neither
// form. Flux and DNS run inside the environment but aren't the tenant's apps.
const (
	logCutPods    = `.{52}-[0-9a-f]{10}`
	logTenantPods = `.+-x-.+|` + logCutPods
	logSystemPods = `.+-x-(?:kube-system|flux-system)-x-.+|` +
		`.+-x-(?:k|ku|kub|kube|kube-s[a-z]*|f|fl|flu|flux|flux-s[a-z]*)-?-[0-9a-f]{10}`
)

var logLevels = map[string]string{
	"":      "",
	"error": `(?i)\b(error|err|fatal|panic|critical|exception)\b`,
	"warn":  `(?i)\b(warn|warning|error|err|fatal|panic|critical|exception)\b`,
}

// LogSearch is what a tenant can ask for.
type LogSearch struct {
	Environment string // an environment's host namespace
	AppID       string
	Range       string // a key of logRanges; default 1h
	Text        string // lines containing this, ignoring case
	Level       string // "error", "warn" (and worse) or empty
	Limit       int
	// Before and After are line times in nanoseconds. Before pages back to
	// older lines; After returns that line's time and newer, oldest first.
	Before, After int64
}

// LogLine is one line of an app's output.
type LogLine struct {
	// Time is nanoseconds since 1970, as a string because JavaScript can't
	// hold it exactly as a number.
	Time      string `json:"time"`
	Message   string `json:"message"`
	App       string `json:"app,omitempty"`
	Pod       string `json:"pod"`
	Container string `json:"container"`
}

// LogReport is a page of log lines, newest first.
type LogReport struct {
	Range     string          `json:"range"`
	Scope     MonitoringScope `json:"scope"`
	Available bool            `json:"available"`
	Reason    string          `json:"reason,omitempty"`
	Lines     []LogLine       `json:"lines"`
	// More is true when the limit was reached, so there may be other lines.
	More bool `json:"more"`
}

// TenantLogsService searches the stored logs of a tenant's own apps.
type TenantLogsService struct {
	logs ports.LogQuerier
	pods ports.HostPodLister
	apps ports.AppRepository
	now  func() time.Time
	busy chan struct{}
}

func NewTenantLogsService(logs ports.LogQuerier, pods ports.HostPodLister, apps ports.AppRepository) *TenantLogsService {
	return &TenantLogsService{logs: logs, pods: pods, apps: apps, now: time.Now, busy: make(chan struct{}, logsConcurrent)}
}

// Search returns log lines. The caller must already have checked that the
// cloudspace is the tenant's.
func (s *TenantLogsService) Search(ctx context.Context, tenantID, cloudSpaceID string, in LogSearch) (*LogReport, error) {
	if in.Range == "" {
		in.Range = "1h"
	}
	span, ok := logRanges[in.Range]
	if !ok {
		return nil, ErrInvalidRange
	}
	level, ok := logLevels[in.Level]
	switch {
	case !ok:
		return nil, fmt.Errorf("%w: level must be error or warn", ErrLogQueryInvalid)
	case !utf8.ValidString(in.Text) || utf8.RuneCountInString(in.Text) > logsMaxText:
		return nil, fmt.Errorf("%w: search text must be at most %d characters", ErrLogQueryInvalid, logsMaxText)
	case in.Before != 0 && in.After != 0:
		return nil, fmt.Errorf("%w: use before or after, not both", ErrLogQueryInvalid)
	}
	if in.Limit <= 0 {
		in.Limit = logsDefaultLimit
	}
	in.Limit = min(in.Limit, logsMaxLimit)

	target, err := resolveMonitoringTarget(ctx, s.pods, s.apps, tenantID, cloudSpaceID, in.Environment, in.AppID)
	if err != nil {
		return nil, err
	}
	rep := &LogReport{Range: in.Range, Scope: target.scope, Available: true, Lines: []LogLine{}}
	if len(target.namespaces) == 0 {
		return rep, nil // no ready environment yet
	}

	end := s.now()
	start := end.Add(-span)
	if t := time.Unix(0, in.Before); in.Before != 0 && t.Before(end) {
		end = t
	}
	if t := time.Unix(0, in.After); in.After != 0 && t.After(start) {
		start = t
	}
	if !start.Before(end) {
		return rep, nil
	}

	ctx, cancel := context.WithTimeout(ctx, logsTimeout)
	defer cancel()
	select {
	case s.busy <- struct{}{}:
		defer func() { <-s.busy }()
	case <-ctx.Done():
		rep.Available, rep.Reason = false, logsUnavailable
		return rep, nil
	}
	entries, err := s.logs.QueryLogs(ctx, ports.LogQuery{
		LogQL: logQL(target, in.Text, level), Start: start, End: end, Limit: in.Limit, Oldest: in.After != 0,
	})
	if err != nil {
		rep.Available, rep.Reason = false, logsUnavailable
		return rep, fmt.Errorf("%w: %w", ErrLogsUnavailable, err)
	}
	own := map[string]bool{}
	for _, ns := range target.namespaces {
		own[ns] = true
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].TimeNS > entries[j].TimeNS })
	for _, e := range entries {
		// The query already pins the namespace. Checked again because a
		// mistake there would show one tenant another's logs.
		if !own[e.Labels["namespace"]] {
			return nil, fmt.Errorf("log search returned a line from namespace %q", e.Labels["namespace"])
		}
		rep.Lines = append(rep.Lines, LogLine{
			Time:      strconv.FormatInt(e.TimeNS, 10),
			Message:   clipLine(e.Line),
			App:       e.Labels["app"],
			Pod:       virtualPodName(e.Labels["pod"]),
			Container: e.Labels["container"],
		})
	}
	rep.More = len(entries) >= in.Limit
	return rep, nil
}

// ErrLogsUnavailable means the log store couldn't answer. Search returns it
// with a report that says so.
var ErrLogsUnavailable = errors.New("log store unavailable")

// logQL builds the query. Everything from the caller is quoted.
func logQL(t monitoringTarget, text, level string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "{namespace=~%s,pod=~%s,pod!~%s}", anchoredRegex(t.namespaces), strconv.Quote(logTenantPods), strconv.Quote(logSystemPods))
	if text != "" {
		fmt.Fprintf(&b, " |~ %s", strconv.Quote("(?i)"+regexp.QuoteMeta(text)))
	}
	if level != "" {
		fmt.Fprintf(&b, " |~ %s", strconv.Quote(level))
	}
	if t.virtualNS != "" {
		// Every app has a namespace of its own. A cut pod name may have lost
		// it, so those are matched by the app label instead.
		fmt.Fprintf(&b, " | pod=~%s or (app=%s and pod=~%s)",
			strconv.Quote(".+-x-"+regexp.QuoteMeta(t.virtualNS)+"-x-.+"), strconv.Quote(t.scope.AppName), strconv.Quote(logCutPods))
	}
	return b.String()
}

// virtualPodName is the pod's name as the tenant knows it.
func virtualPodName(host string) string {
	name, _, _ := strings.Cut(host, "-x-")
	return name
}

func clipLine(s string) string {
	if len(s) <= logsMaxLine {
		return s
	}
	return strings.ToValidUTF8(s[:logsMaxLine], "") + "…"
}
