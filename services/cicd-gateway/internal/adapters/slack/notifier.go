// Package slack posts platform run status changes to one Slack channel
// through an incoming webhook.
package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/ports"
)

const (
	queueSize   = 500
	maxAttempts = 4
	maxWait     = time.Minute
)

// Notifier queues notices and sends them one at a time, in order.
type Notifier struct {
	webhookURL string
	pageURL    string
	http       *http.Client
	queue      chan ports.RunNotice
	// gap keeps under Slack's limit of about one message a second.
	gap     time.Duration
	backoff time.Duration
}

// New checks webhookURL and returns a Notifier; call Run to start sending.
// pageURL, if set, is linked from every message.
func New(webhookURL, pageURL string) (*Notifier, error) {
	u, err := url.Parse(webhookURL)
	// The URL is a credential, so it never goes in an error.
	if err != nil || u.Scheme != "https" || u.Host != "hooks.slack.com" {
		return nil, errors.New("the Slack webhook must be an https://hooks.slack.com/... address")
	}
	return newNotifier(webhookURL, pageURL), nil
}

func newNotifier(webhookURL, pageURL string) *Notifier {
	return &Notifier{
		webhookURL: webhookURL, pageURL: pageURL,
		http:  &http.Client{Timeout: 10 * time.Second},
		queue: make(chan ports.RunNotice, queueSize),
		gap:   1100 * time.Millisecond, backoff: 2 * time.Second,
	}
}

// NotifyRun queues n, or drops it with a warning when the queue is full.
func (n *Notifier) NotifyRun(notice ports.RunNotice) {
	if text(notice, n.pageURL) == "" {
		return
	}
	select {
	case n.queue <- notice:
	default:
		slog.Warn("slack queue full, notice dropped", "run_id", notice.Run.ID, "status", notice.Run.Status)
	}
}

// Run sends queued notices until ctx is done.
func (n *Notifier) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case notice := <-n.queue:
			if err := n.send(ctx, text(notice, n.pageURL)); err != nil {
				slog.Warn("slack notice not sent", "run_id", notice.Run.ID, "status", notice.Run.Status, "error", err)
			}
			sleep(ctx, n.gap)
		}
	}
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// send posts one message, retrying when Slack is rate limiting or down.
func (n *Notifier) send(ctx context.Context, msg string) error {
	body, err := json.Marshal(map[string]any{"text": msg, "unfurl_links": false, "unfurl_media": false})
	if err != nil {
		return err
	}
	var last error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		wait := n.backoff << attempt
		retry, after, err := n.post(ctx, body)
		if err == nil {
			return nil
		}
		last = err
		if !retry {
			return err
		}
		if after > 0 {
			wait = after
		}
		if attempt < maxAttempts-1 {
			sleep(ctx, min(wait, maxWait))
		}
	}
	return last
}

func (n *Notifier) post(ctx context.Context, body []byte) (retry bool, after time.Duration, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.webhookURL, bytes.NewReader(body))
	if err != nil {
		return false, 0, errors.New("build the Slack request")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.http.Do(req)
	if err != nil {
		// url.Error prints the webhook URL; keep only the cause.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return true, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 300 {
		return false, 0, nil
	}
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
	secs, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
	return resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500,
		time.Duration(secs) * time.Second,
		fmt.Errorf("slack answered %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
}

// escape stops commit messages and reasons from being read as Slack
// markup, such as <!channel>.
var escape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace

// text is the message for a notice, or "" for a status not announced
// (queued: the start follows).
func text(n ports.RunNotice, pageURL string) string {
	run := n.Run
	var icon, what string
	switch run.Status {
	case domain.StatusRunning:
		icon, what = ":hourglass_flowing_sand:", "started"
		if n.Previous == domain.StatusAwaitingApproval {
			icon, what = ":rocket:", "approved, deploying"
		}
	case domain.StatusAwaitingApproval:
		icon, what = ":raised_hand:", "is waiting for approval"
		if env := stageEnv(run, "approve-", domain.StatusAwaitingApproval); env != "" {
			what += " to deploy to " + escape(env)
		}
	case domain.StatusSuccess:
		icon, what = ":white_check_mark:", "succeeded"
		if env := stageEnv(run, "deploy-", domain.StatusSuccess); env != "" {
			what = "deployed to " + escape(env)
		}
	case domain.StatusFailed:
		icon, what = ":x:", "failed"
		for _, s := range run.Stages {
			if s.Status == domain.StatusFailed {
				what += " at " + escape(s.Name)
				break
			}
		}
	case domain.StatusCancelled:
		icon, what = ":no_entry_sign:", "was cancelled"
	default:
		return ""
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s *%s* %s", icon, escape(n.Pipeline.Name), what)
	if run.DurationSec != nil && run.IsTerminal() {
		fmt.Fprintf(&b, " (%s)", time.Duration(*run.DurationSec)*time.Second)
	}

	var details []string
	if run.Commit != "" {
		details = append(details, fmt.Sprintf("<https://github.com/%s/commit/%s|%s>",
			escape(n.Pipeline.Repository), escape(run.Commit), escape(short(run.Commit, 7))))
	}
	switch {
	case run.TriggerType == domain.TriggerPR:
		details = append(details, "PR check")
	case run.Branch != "":
		details = append(details, escape(run.Branch))
	}
	if title, _, _ := strings.Cut(strings.TrimSpace(run.Message), "\n"); title != "" {
		details = append(details, escape(short(title, 120)))
	}
	if len(details) > 0 {
		b.WriteString("\n" + strings.Join(details, " · "))
	}
	if run.StatusReason != "" && (run.Status == domain.StatusFailed || run.Status == domain.StatusCancelled) {
		b.WriteString("\n> " + escape(short(strings.Join(strings.Fields(run.StatusReason), " "), 300)))
	}
	if pageURL != "" {
		fmt.Fprintf(&b, "\n<%s|Open in Symphony>", pageURL)
	}
	return b.String()
}

// stageEnv is the environment of the last prefix stage in status.
func stageEnv(run *domain.PipelineRun, prefix string, status domain.RunStatus) string {
	env := ""
	for _, s := range run.Stages {
		if name, ok := strings.CutPrefix(s.Name, prefix); ok && s.Status == status {
			env = name
		}
	}
	return env
}

func short(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n <= 7 { // a commit sha
		return string(r[:n])
	}
	return string(r[:n]) + "…"
}
