package services

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/ports"
)

var (
	ErrRemediationNotFound = errors.New("fix not found")
	// ErrRemediationState means the fix can't take that action now (e.g.
	// approving one already rejected, or a second fix while one is running).
	ErrRemediationState = errors.New("fix can't do that now")
	ErrInvalidEdit      = errors.New("invalid edit")
	// ErrApplyFailed wraps a platform error while applying or undoing.
	ErrApplyFailed = errors.New("the change couldn't be made")
)

const (
	// suspectWindow is how long before an incident started a deploy must
	// have landed to be proposed as its cause.
	suspectWindow = 30 * time.Minute
	// verifyPasses is how many healthy checks in a row verify a fix.
	verifyPasses = 3
	maxChecks    = 40
	// maxMemoryMi caps "raise memory" proposals; beyond it the app needs a
	// person to look at it, not more memory.
	maxMemoryMi = 4096
)

// RemediationService proposes fixes for app incidents and applies the ones
// a person approves. Proposals are rule-based: a deploy shortly before the
// incident suggests rolling it back; running out of memory suggests more
// memory. Nothing changes without an approval, and every applied fix can
// be undone.
type RemediationService struct {
	repo     ports.Repository
	apps     ports.AppIncidentRepository
	fixes    ports.RemediationRepository
	platform ports.AppPlatform
	window   time.Duration // how long a fix has to prove itself
	now      func() time.Time
}

func NewRemediationService(repo ports.Repository, apps ports.AppIncidentRepository, fixes ports.RemediationRepository, platform ports.AppPlatform, window time.Duration) *RemediationService {
	return &RemediationService{repo: repo, apps: apps, fixes: fixes, platform: platform, window: window, now: time.Now}
}

// WithClock replaces time.Now (tests).
func (s *RemediationService) WithClock(now func() time.Time) *RemediationService {
	s.now = now
	return s
}

// List returns the incident's fixes, proposing them first if it has none.
func (s *RemediationService) List(ctx context.Context, inc *domain.Incident) ([]domain.Remediation, error) {
	if inc.AppID == "" {
		return []domain.Remediation{}, nil
	}
	existing, err := s.fixes.ListRemediations(ctx, inc.ID)
	if err != nil {
		return nil, err
	}
	if len(existing) > 0 || inc.Status == domain.StatusResolved {
		return nonNil(s.closeMadeElsewhere(ctx, inc, existing)), nil
	}
	if err := s.propose(ctx, inc); err != nil {
		return nil, err
	}
	existing, err = s.fixes.ListRemediations(ctx, inc.ID)
	return nonNil(existing), err
}

// closeMadeElsewhere withdraws a proposed rollback once the app already runs
// the version it goes back to, because someone rolled it back another way (an
// agent's proposal, or the app's own page).
func (s *RemediationService) closeMadeElsewhere(ctx context.Context, inc *domain.Incident, fixes []domain.Remediation) []domain.Remediation {
	for i := range fixes {
		rm := &fixes[i]
		if rm.Kind != domain.RemediationRollback || rm.Status != domain.RemediationProposed || inc.Status == domain.StatusResolved {
			continue
		}
		revs, err := s.platform.ListRevisions(ctx, inc.TenantID, inc.AppID)
		if err != nil {
			return fixes // still worth showing
		}
		for _, r := range revs.Revisions {
			if !r.IsCurrent || r.Image != rm.TargetImage {
				continue
			}
			done, now := *rm, s.now().UTC()
			done.Status, done.DecidedBy, done.DecidedAt = domain.RemediationRejected, "system", &now
			done.Reason = fmt.Sprintf("%s already runs %s", inc.AppName, versionLabel(rm.TargetImage))
			if s.transition(ctx, &done, domain.RemediationProposed) == nil {
				*rm = done
				_ = s.event(ctx, inc.ID, "fix_rejected", "Not needed any more: "+rm.Title+" ("+rm.Reason+")", "system", rm)
			}
			break
		}
	}
	return fixes
}

func nonNil(r []domain.Remediation) []domain.Remediation {
	if r == nil {
		return []domain.Remediation{}
	}
	return r
}

func (s *RemediationService) propose(ctx context.Context, inc *domain.Incident) error {
	revs, err := s.platform.ListRevisions(ctx, inc.TenantID, inc.AppID)
	if err != nil {
		return fmt.Errorf("read app history: %w", err)
	}
	events, err := s.repo.ListEvents(ctx, inc.ID)
	if err != nil {
		return err
	}
	ranked := 0
	if rm := s.rollbackProposal(ctx, inc, revs, predicted(events)); rm != nil {
		rm.Rank = ranked
		ranked++
		if err := s.saveProposal(ctx, rm); err != nil {
			return err
		}
	}
	if ranOutOfMemory(events) {
		if rm := s.memoryProposal(inc, revs); rm != nil {
			rm.Rank = ranked
			if err := s.saveProposal(ctx, rm); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *RemediationService) saveProposal(ctx context.Context, rm *domain.Remediation) error {
	created, err := s.fixes.SaveRemediation(ctx, rm)
	if err != nil || !created {
		return err
	}
	return s.event(ctx, rm.IncidentID, "fix_proposed", "Proposed fix: "+rm.Title, "system", rm)
}

// rollbackProposal suggests going back to the version that ran before the
// latest deploy in the suspect window.
func (s *RemediationService) rollbackProposal(ctx context.Context, inc *domain.Incident, revs *ports.AppRevisions, predicted bool) *domain.Remediation {
	changes, err := s.apps.ListAppChanges(ctx, inc.AppID, inc.CreatedAt.Add(-suspectWindow), inc.CreatedAt)
	if err != nil {
		return nil
	}
	var suspect *domain.AppChange
	for i := range changes {
		if changesVersion(changes[i].Kind) {
			suspect = &changes[i]
		}
	}
	if suspect == nil {
		return nil
	}
	var current, target *ports.AppRevision
	for i := range revs.Revisions {
		r := &revs.Revisions[i]
		switch {
		case r.IsCurrent:
			current = r
		case target == nil && !r.CreatedAt.After(suspect.OccurredAt):
			target = r // newest first, so the last version before the deploy
		}
	}
	if current == nil || target == nil || target.Image == "" {
		return nil
	}
	// A rollback only changes the image. If the failing change left the image
	// alone (a health check, say), rolling back does nothing, so don't offer it.
	if target.Image == current.Image {
		return nil
	}

	undone, _ := s.apps.ListAppChanges(ctx, inc.AppID, suspect.OccurredAt, s.now())
	br := s.baseBlastRadius(inc, revs.Replicas)
	for _, c := range undone {
		if changesVersion(c.Kind) {
			br.ChangesUndone = append(br.ChangesUndone, domain.ChangeRef{
				Kind: c.Kind, Version: c.Version, Image: c.Image, Commit: c.CommitSHA, ActorEmail: c.ActorEmail, OccurredAt: c.OccurredAt,
			})
		}
	}
	br.Migrations = "unknown"
	br.MigrationsNote = "Tantilium can't see whether the release being undone changed your database. If it did, rolling back the app won't undo that change."
	br.ResourceChange, br.CostNote = "Same size as now", "No change in cost"
	if current.MemoryLimit != target.MemoryLimit || current.CPULimit != target.CPULimit {
		br.ResourceChange = fmt.Sprintf("Size goes back to the earlier one (memory %s → %s, CPU %s → %s)",
			orUnset(current.MemoryLimit), orUnset(target.MemoryLimit), orUnset(current.CPULimit), orUnset(target.CPULimit))
		br.CostNote = "Cost follows the size change"
	}

	who := ""
	if suspect.ActorEmail != "" {
		who = " by " + suspect.ActorEmail
	}
	minutes := int(inc.CreatedAt.Sub(suspect.OccurredAt).Minutes())
	rationale := fmt.Sprintf("%s started failing %s after %s was deployed%s. %s is the version that ran before that deploy.",
		inc.AppName, minutesLabel(minutes), versionLabel(suspect.Image), who, versionLabel(target.Image))
	if predicted {
		rationale = fmt.Sprintf("%s hasn't failed yet. The warning came %s after %s was deployed%s. %s is the version that ran before that deploy.",
			inc.AppName, minutesLabel(minutes), versionLabel(suspect.Image), who, versionLabel(target.Image))
	}
	return &domain.Remediation{
		ID: uuid.NewString(), IncidentID: inc.ID, AppID: inc.AppID, TenantID: inc.TenantID,
		Kind: domain.RemediationRollback, Status: domain.RemediationProposed,
		Title:          fmt.Sprintf("Roll %s back to %s", inc.AppName, versionLabel(target.Image)),
		Rationale:      rationale,
		TargetRevision: target.Revision, TargetImage: target.Image,
		BlastRadius: br,
		Evidence: append(append([]domain.Evidence{}, inc.SummaryEvidence...), domain.Evidence{
			Kind: "change", Label: changeMessage(suspect), Ref: "change/" + suspect.EventID,
		}),
		Checks: []domain.VerificationCheck{}, ProposedAt: s.now().UTC(),
	}
}

// memoryProposal suggests twice the current memory limit.
func (s *RemediationService) memoryProposal(inc *domain.Incident, revs *ports.AppRevisions) *domain.Remediation {
	cur, ok := parseMi(revs.MemoryLimit)
	if !ok || cur <= 0 || cur >= maxMemoryMi {
		return nil
	}
	next := cur * 2
	if next > maxMemoryMi {
		next = maxMemoryMi
	}
	limit := formatMi(next)
	br := s.baseBlastRadius(inc, revs.Replicas)
	br.Migrations = "none"
	br.ResourceChange = fmt.Sprintf("Memory limit %s → %s", revs.MemoryLimit, limit)
	br.CostNote = "More memory costs more: the app's monthly cost goes up with its size"
	return &domain.Remediation{
		ID: uuid.NewString(), IncidentID: inc.ID, AppID: inc.AppID, TenantID: inc.TenantID,
		Kind: domain.RemediationRaiseMemory, Status: domain.RemediationProposed,
		Title:       fmt.Sprintf("Give %s more memory: %s → %s", inc.AppName, revs.MemoryLimit, limit),
		Rationale:   fmt.Sprintf("%s ran out of memory (limit %s) and was restarted. More memory stops the restarts if it needs more, but won't fix a leak.", inc.AppName, revs.MemoryLimit),
		MemoryLimit: limit, BlastRadius: br,
		Evidence:   append([]domain.Evidence{}, inc.SummaryEvidence...),
		Checks:     []domain.VerificationCheck{},
		ProposedAt: s.now().UTC(),
	}
}

func (s *RemediationService) baseBlastRadius(inc *domain.Incident, replicas int) domain.BlastRadius {
	br := domain.BlastRadius{
		AppsAffected:       []string{inc.AppName},
		OtherAppsUntouched: true,
		Pace:               "Copies are replaced one at a time",
		ExpectedDowntime:   "None expected: copies that are working keep serving while new ones start",
	}
	if replicas <= 1 {
		br.ExpectedDowntime = "None expected if the app is up: the new copy starts before the old one stops. If it's down now, it's back once the new copy is ready"
	}
	return br
}

type Edits struct {
	TargetRevision int `json:"target_revision"`
}

// Approve applies a proposed fix as actor and starts verifying it.
func (s *RemediationService) Approve(ctx context.Context, inc *domain.Incident, id string, actor ports.Actor, edits *Edits) (*domain.Remediation, error) {
	rm, err := s.get(ctx, inc, id)
	if err != nil {
		return nil, err
	}
	if rm.Status != domain.RemediationProposed || inc.Status == domain.StatusResolved {
		return nil, ErrRemediationState
	}
	all, err := s.fixes.ListRemediations(ctx, inc.ID)
	if err != nil {
		return nil, err
	}
	for _, o := range all {
		if o.Status == domain.RemediationApplying || o.Status == domain.RemediationVerifying {
			return nil, fmt.Errorf("%w: another fix is still being checked", ErrRemediationState)
		}
	}
	revs, err := s.platform.ListRevisions(ctx, inc.TenantID, inc.AppID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrApplyFailed, err)
	}

	if rm.Kind == domain.RemediationRollback {
		if edits != nil && edits.TargetRevision != 0 && edits.TargetRevision != rm.TargetRevision {
			found := false
			for _, r := range revs.Revisions {
				if r.Revision == edits.TargetRevision && !r.IsCurrent {
					rm.TargetRevision, rm.TargetImage, found = r.Revision, r.Image, true
					rm.Title = fmt.Sprintf("Roll %s back to %s", inc.AppName, versionLabel(r.Image))
				}
			}
			if !found {
				return nil, fmt.Errorf("%w: revision %d isn't an earlier version of this app", ErrInvalidEdit, edits.TargetRevision)
			}
		}
		for _, r := range revs.Revisions {
			if r.IsCurrent {
				rm.FromRevision, rm.FromImage = r.Revision, r.Image
			}
		}
		if rm.FromRevision == 0 {
			return nil, fmt.Errorf("%w: the app's current version is unknown, so it couldn't be undone", ErrApplyFailed)
		}
	}

	now := s.now().UTC()
	rm.Status, rm.DecidedBy, rm.DecidedAt = domain.RemediationApplying, actor.Email, &now
	if err := s.transition(ctx, rm, domain.RemediationProposed); err != nil {
		return nil, err
	}
	_ = s.event(ctx, inc.ID, "fix_approved", fmt.Sprintf("%s approved: %s", who(actor), rm.Title), actor.Email, rm)

	switch rm.Kind {
	case domain.RemediationRollback:
		err = s.platform.Rollback(ctx, inc.TenantID, inc.AppID, rm.TargetRevision, actor, inc.ID, rm.ID)
	case domain.RemediationRaiseMemory:
		rm.FromMemoryLimit, rm.FromMemoryRequest, err = s.platform.SetMemory(ctx, inc.TenantID, inc.AppID, rm.MemoryLimit, "", actor, inc.ID, rm.ID)
	}
	if err != nil {
		rm.Status, rm.Error, rm.FinishedAt = domain.RemediationFailed, err.Error(), &now
		_ = s.transition(ctx, rm, domain.RemediationApplying)
		_ = s.event(ctx, inc.ID, "verification", "The fix couldn't be applied, so nothing changed: "+err.Error(), "system", rm)
		return rm, fmt.Errorf("%w: %v", ErrApplyFailed, err)
	}
	until := now.Add(s.window)
	rm.Status, rm.AppliedAt, rm.VerifyUntil = domain.RemediationVerifying, &now, &until
	if err := s.transition(ctx, rm, domain.RemediationApplying); err != nil {
		return nil, err
	}
	return rm, nil
}

// Reject records that a person decided against a proposed fix.
func (s *RemediationService) Reject(ctx context.Context, inc *domain.Incident, id string, actor ports.Actor, reason string) (*domain.Remediation, error) {
	rm, err := s.get(ctx, inc, id)
	if err != nil {
		return nil, err
	}
	if rm.Status != domain.RemediationProposed {
		return nil, ErrRemediationState
	}
	now := s.now().UTC()
	rm.Status, rm.DecidedBy, rm.DecidedAt, rm.Reason = domain.RemediationRejected, actor.Email, &now, strings.TrimSpace(reason)
	if err := s.transition(ctx, rm, domain.RemediationProposed); err != nil {
		return nil, err
	}
	msg := fmt.Sprintf("%s rejected: %s", who(actor), rm.Title)
	if rm.Reason != "" {
		msg += " (" + rm.Reason + ")"
	}
	_ = s.event(ctx, inc.ID, "fix_rejected", msg, actor.Email, rm)
	return rm, nil
}

// Undo puts the app back the way it was before an applied fix.
func (s *RemediationService) Undo(ctx context.Context, inc *domain.Incident, id string, actor ports.Actor, reason string) (*domain.Remediation, error) {
	rm, err := s.get(ctx, inc, id)
	if err != nil {
		return nil, err
	}
	undoable := rm.AppliedAt != nil && (rm.Status == domain.RemediationVerifying || rm.Status == domain.RemediationSucceeded || rm.Status == domain.RemediationFailed)
	if !undoable {
		return nil, ErrRemediationState
	}
	from := rm.Status
	switch rm.Kind {
	case domain.RemediationRollback:
		err = s.platform.Rollback(ctx, inc.TenantID, inc.AppID, rm.FromRevision, actor, inc.ID, rm.ID)
	case domain.RemediationRaiseMemory:
		_, _, err = s.platform.SetMemory(ctx, inc.TenantID, inc.AppID, rm.FromMemoryLimit, rm.FromMemoryRequest, actor, inc.ID, rm.ID)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrApplyFailed, err)
	}
	now := s.now().UTC()
	rm.Status, rm.UndoneBy, rm.UndoneAt = domain.RemediationUndone, actor.Email, &now
	if reason = strings.TrimSpace(reason); reason != "" {
		rm.Reason = reason
	}
	if err := s.transition(ctx, rm, from); err != nil {
		// The verifier finished it meanwhile; the app is already undone, so
		// record that over whatever it wrote.
		if !errors.Is(err, ErrRemediationState) {
			return nil, err
		}
		cur, gerr := s.fixes.GetRemediation(ctx, rm.ID)
		if gerr != nil {
			return nil, gerr
		}
		if err := s.transition(ctx, rm, cur.Status); err != nil {
			return nil, err
		}
	}
	msg := fmt.Sprintf("%s undid: %s", who(actor), rm.Title)
	switch rm.Kind {
	case domain.RemediationRollback:
		msg += fmt.Sprintf(". %s is back on %s", inc.AppName, versionLabel(rm.FromImage))
	case domain.RemediationRaiseMemory:
		msg += fmt.Sprintf(". Memory limit is back to %s", orUnset(rm.FromMemoryLimit))
	}
	_ = s.event(ctx, inc.ID, "undo", msg, actor.Email, rm)
	return rm, nil
}

// VerifyAll checks every fix that is being verified once.
func (s *RemediationService) VerifyAll(ctx context.Context) {
	fixes, err := s.fixes.ListRemediationsByStatus(ctx, domain.RemediationVerifying)
	if err != nil {
		return
	}
	for i := range fixes {
		s.verify(ctx, &fixes[i])
	}
}

// RunVerifier calls VerifyAll every interval until ctx is cancelled.
func (s *RemediationService) RunVerifier(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.VerifyAll(ctx)
		}
	}
}

func (s *RemediationService) verify(ctx context.Context, rm *domain.Remediation) {
	inc, err := s.repo.GetIncident(ctx, rm.IncidentID)
	if err != nil {
		return
	}
	now := s.now().UTC()
	check := domain.VerificationCheck{At: now}
	h, err := s.platform.Health(ctx, rm.TenantID, rm.AppID)
	if err != nil {
		check.Summary = "Couldn't check the app just now"
	} else {
		check.Healthy, check.Ready, check.Desired = h.Healthy, h.Ready, h.Desired
		check.RolledOut = h.Ready >= h.Desired && h.Desired > 0
		if rm.Kind == domain.RemediationRollback {
			check.RolledOut = check.RolledOut && len(h.Images) == 1 && h.Images[0] == rm.TargetImage
		}
		switch {
		case check.Healthy && check.RolledOut:
			check.Summary = fmt.Sprintf("Healthy: %d of %d copies ready", h.Ready, h.Desired)
		case !check.RolledOut && h.Healthy:
			check.Summary = fmt.Sprintf("Rolling out: %d of %d copies ready", h.Ready, h.Desired)
		default:
			check.Summary = h.Summary
		}
	}
	rm.Checks = append(rm.Checks, check)
	if len(rm.Checks) > maxChecks {
		rm.Checks = rm.Checks[len(rm.Checks)-maxChecks:]
	}

	passed := len(rm.Checks) >= verifyPasses
	for _, c := range rm.Checks[max(0, len(rm.Checks)-verifyPasses):] {
		passed = passed && c.Healthy && c.RolledOut
	}
	var msg string
	switch {
	case passed:
		rm.Status, rm.FinishedAt = domain.RemediationSucceeded, &now
		msg = fmt.Sprintf("Fix verified: %s is healthy again (%s). You can still undo it.", inc.AppName, check.Summary)
	case rm.VerifyUntil != nil && now.After(*rm.VerifyUntil):
		rm.Status, rm.FinishedAt = domain.RemediationFailed, &now
		msg = fmt.Sprintf("Fix not verified: after %s, %s is still not healthy (%s). You can undo it.", minutesLabel(int(s.window.Minutes())), inc.AppName, check.Summary)
	}
	// Only while still verifying: an Undo meanwhile wins.
	if s.transition(ctx, rm, domain.RemediationVerifying) == nil && msg != "" {
		_ = s.event(ctx, rm.IncidentID, "verification", msg, "system", rm)
	}
}

// transition saves rm if its stored status is still from.
func (s *RemediationService) transition(ctx context.Context, rm *domain.Remediation, from domain.RemediationStatus) error {
	ok, err := s.fixes.UpdateRemediation(ctx, rm, from)
	if err != nil {
		return err
	}
	if !ok {
		return ErrRemediationState
	}
	return nil
}

func (s *RemediationService) get(ctx context.Context, inc *domain.Incident, id string) (*domain.Remediation, error) {
	rm, err := s.fixes.GetRemediation(ctx, id)
	if err != nil || rm == nil || rm.IncidentID != inc.ID {
		return nil, ErrRemediationNotFound
	}
	return rm, nil
}

func (s *RemediationService) event(ctx context.Context, incidentID, kind, msg, author string, rm *domain.Remediation) error {
	return s.repo.AppendEvent(ctx, &domain.IncidentEvent{
		ID: uuid.NewString(), IncidentID: incidentID, EventType: kind, Message: msg, Author: author,
		Metadata:   map[string]interface{}{"remediation_id": rm.ID, "kind": string(rm.Kind), "status": string(rm.Status)},
		OccurredAt: s.now().UTC(),
	})
}

// predicted is whether the app was still working when the incident opened:
// its first signal is a forecast.
func predicted(events []domain.IncidentEvent) bool {
	for _, e := range events {
		if e.EventType == "signal" {
			return e.Metadata["kind"] == signalMemoryForecast
		}
	}
	return false
}

func ranOutOfMemory(events []domain.IncidentEvent) bool {
	for _, e := range events {
		if e.EventType == "signal" && e.Metadata["kind"] == "oom_killed" {
			return true
		}
	}
	return false
}

// changesVersion is whether a change kind can be what a rollback undoes.
func changesVersion(kind string) bool {
	return kind == "update" || kind == "image" || kind == "rollback"
}

func who(a ports.Actor) string {
	if a.Email != "" {
		return a.Email
	}
	return "Someone"
}

func orUnset(s string) string {
	if s == "" {
		return "not set"
	}
	return s
}

// versionLabel names a version by its image tag ("v2"), or the image. A
// pinned digest ("app:v2@sha256:…") is dropped so the tag shows.
func versionLabel(image string) string {
	if image == "" {
		return "the previous version"
	}
	if i := strings.Index(image, "@"); i >= 0 {
		image = image[:i]
	}
	if i := strings.LastIndex(image, ":"); i >= 0 && !strings.Contains(image[i:], "/") {
		return image[i+1:]
	}
	return image
}

func minutesLabel(m int) string {
	switch {
	case m <= 0:
		return "right"
	case m == 1:
		return "1 minute"
	}
	return fmt.Sprintf("%d minutes", m)
}

// parseMi reads a Kubernetes memory quantity as MiB.
func parseMi(q string) (int64, bool) {
	q = strings.TrimSpace(q)
	units := []struct {
		suffix string
		mi     float64
	}{{"Ki", 1.0 / 1024}, {"Mi", 1}, {"Gi", 1024}, {"Ti", 1024 * 1024}, {"K", 1000.0 / 1048576}, {"M", 1e6 / 1048576}, {"G", 1e9 / 1048576}}
	for _, u := range units {
		if strings.HasSuffix(q, u.suffix) {
			n, err := strconv.ParseFloat(strings.TrimSuffix(q, u.suffix), 64)
			return int64(n * u.mi), err == nil
		}
	}
	n, err := strconv.ParseFloat(q, 64)
	return int64(n / 1048576), err == nil && q != ""
}

func formatMi(mi int64) string {
	if mi%1024 == 0 {
		return fmt.Sprintf("%dGi", mi/1024)
	}
	return fmt.Sprintf("%dMi", mi)
}
