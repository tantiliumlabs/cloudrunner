package http

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/application"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/ports"
)

const maxNote = 500

// person is who is asking: a super admin, or a tenant's user.
type person struct {
	id, email string
	tenant    string // empty: super admin
}

func (p person) staff() bool { return p.tenant == "" }

// owns says whether the person may see and change the cluster.
func (p person) owns(c domain.Cluster) bool { return p.staff() || c.TenantID == p.tenant }

// showPause leaves out who paused it when a tenant looks at someone else's
// pause: that may be staff.
func (p person) showPause(x domain.Pause) *domain.Pause {
	if !p.staff() && x.By != p.email {
		x.By = ""
	}
	return &x
}

func (p person) showReview(r domain.Review) domain.Review {
	if !p.staff() && r.Person != nil && r.Person.By != p.email {
		o := *r.Person
		o.By = ""
		r.Person = &o
	}
	return r
}

type personKey struct{}

func caller(r *http.Request) person {
	p, _ := r.Context().Value(personKey{}).(person)
	return p
}

// requirePerson lets in super admins, and customers with a tenant. Service
// accounts and anyone else have no business here.
func requirePerson(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := middleware.ClaimsFromContext(r.Context())
		p := person{}
		switch {
		case ok && c.UserType == "super_admin":
			p = person{id: c.UserID, email: c.Email}
		case ok && c.UserType == "customer":
			// Not every customer's token carries a tenant; then the user
			// is the tenant, as in the platform's other services.
			p = person{id: c.UserID, email: c.Email, tenant: c.TenantID}
			if p.tenant == "" {
				p.tenant = c.UserID
			}
		default:
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "not allowed"})
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), personKey{}, p)))
	})
}

// ownClusters are the clusters the person may see.
func (a *api) ownClusters(ctx context.Context, p person) ([]domain.Cluster, error) {
	all, err := a.NodesManager.Clusters(ctx)
	if err != nil || p.staff() {
		return all, err
	}
	var out []domain.Cluster
	for _, c := range all {
		if p.owns(c) {
			out = append(out, c)
		}
	}
	return out, nil
}

// mayUse answers the request itself when the cluster isn't the person's. A
// cluster that isn't theirs and one that doesn't exist look the same.
func (a *api) mayUse(w http.ResponseWriter, r *http.Request, cluster string) bool {
	p := caller(r)
	if p.staff() {
		return true // history outlives a cluster that is gone
	}
	cs, err := a.ownClusters(r.Context(), p)
	if err != nil {
		a.fail(w, http.StatusBadGateway, "nodes-manager", err)
		return false
	}
	for _, c := range cs {
		if c.ID == cluster {
			return true
		}
	}
	notFound(w)
	return false
}

func (a *api) ownCluster(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.mayUse(w, r, chi.URLParam(r, "cluster")) {
			next.ServeHTTP(w, r)
		}
	})
}

// queryCluster reads ?cluster=. Only a super admin may leave it out.
func (a *api) queryCluster(w http.ResponseWriter, r *http.Request) (string, bool) {
	c := r.URL.Query().Get("cluster")
	if c == "" && !caller(r).staff() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cluster is required"})
		return "", false
	}
	return c, a.mayUse(w, r, c)
}

func notFound(w http.ResponseWriter) {
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
}

func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		notFound(w)
		return 0, false
	}
	return id, true
}

// note reads {"reason": "..."}; an empty body is an empty reason.
func note(w http.ResponseWriter, r *http.Request) (string, bool) {
	var body struct {
		Reason string `json:"reason"`
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body)
	if err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return "", false
	}
	s := strings.TrimSpace(body.Reason)
	if len([]rune(s)) > maxNote {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the reason may be at most 500 characters"})
		return "", false
	}
	return s, true
}

type reviewView struct {
	domain.Review
	Status domain.ReviewStatus `json:"status"`
}

func (a *api) reviews(w http.ResponseWriter, r *http.Request) {
	cluster, ok := a.queryCluster(w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	rs, err := a.Reviews.Reviews(r.Context(), cluster, limit)
	if err != nil {
		a.fail(w, http.StatusInternalServerError, "reviews", err)
		return
	}
	out, now, p := []reviewView{}, time.Now(), caller(r)
	for _, x := range rs {
		out = append(out, reviewView{p.showReview(x), x.Status(now)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"reviews": out})
}

// answer records a person's decision on a review. It counts over the
// agent's, whichever came first.
func (a *api) answer(approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		reason, ok := note(w, r)
		if !ok {
			return
		}
		x, err := a.Reviews.Review(r.Context(), id)
		if errors.Is(err, ports.ErrNotFound) {
			notFound(w)
			return
		}
		if err != nil {
			a.fail(w, http.StatusInternalServerError, "reviews", err)
			return
		}
		if !a.mayUse(w, r, x.Cluster) {
			return
		}
		p, now := caller(r), time.Now()
		x, err = a.Reviews.SetReviewPerson(r.Context(), id, domain.Opinion{Approve: approve, Reason: reason, By: p.email, At: now})
		if errors.Is(err, ports.ErrReviewClosed) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "this review has expired; Plimsoll asks again if it still wants to shrink the pool"})
			return
		}
		if err != nil {
			a.fail(w, http.StatusInternalServerError, "reviews", err)
			return
		}
		a.Log.Info("review decided by a person", zap.Int64("review", id), zap.String("pool", x.String()), zap.Bool("approve", approve), zap.String("user", p.id))
		writeJSON(w, http.StatusOK, reviewView{p.showReview(*x), x.Status(now)})
	}
}

// pauseTarget is the cluster in the path, or every cluster.
func pauseTarget(r *http.Request) string {
	if c := chi.URLParam(r, "cluster"); c != "" {
		return c
	}
	return domain.AllClusters
}

func (a *api) pause(w http.ResponseWriter, r *http.Request) {
	reason, ok := note(w, r)
	if !ok {
		return
	}
	if reason == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "a reason is required"})
		return
	}
	p, target := caller(r), pauseTarget(r)
	if err := a.Pauses.SetPause(r.Context(), domain.Pause{Cluster: target, Reason: reason, By: p.email, At: time.Now(), Staff: p.staff()}); err != nil {
		a.fail(w, http.StatusInternalServerError, "pauses", err)
		return
	}
	a.Log.Info("paused", zap.String("cluster", target), zap.String("user", p.id), zap.String("reason", reason))
	writeJSON(w, http.StatusOK, map[string]any{"cluster": target, "paused": true})
}

func (a *api) resume(w http.ResponseWriter, r *http.Request) {
	p, target := caller(r), pauseTarget(r)
	if !p.staff() {
		ps, err := a.Pauses.Pauses(r.Context())
		if err != nil {
			a.fail(w, http.StatusInternalServerError, "pauses", err)
			return
		}
		for _, x := range ps {
			if x.Cluster == target && x.Staff {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "the platform team paused this cluster; ask support to end it"})
				return
			}
		}
	}
	if err := a.Pauses.EndPause(r.Context(), target); err != nil {
		a.fail(w, http.StatusInternalServerError, "pauses", err)
		return
	}
	a.Log.Info("resumed", zap.String("cluster", target), zap.String("user", p.id))
	writeJSON(w, http.StatusOK, map[string]any{"cluster": target, "paused": false})
}

// explain asks the agent to explain one decision. Asking twice returns the
// same run, unless that one failed.
func (a *api) explain(w http.ResponseWriter, r *http.Request) {
	d, ok := a.decision(w, r)
	if !ok {
		return
	}
	if a.Reviewer == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "no agent is configured"})
		return
	}
	if d.ExplainRun != "" {
		if ans, err := a.Reviewer.Answer(r.Context(), d.ExplainRun); err != nil || !ans.Failed {
			writeJSON(w, http.StatusAccepted, map[string]string{"run_id": d.ExplainRun})
			return
		}
	}
	run, err := a.Reviewer.Ask(r.Context(), d.Plan.Cluster, true, application.ExplainPrompt(*d))
	if err == nil {
		err = a.Explanations.SetExplainRun(r.Context(), d.ID, run)
	}
	if err != nil {
		a.fail(w, http.StatusBadGateway, "the agent", err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"run_id": run})
}

// explanation is running, done or failed; text only when done.
func (a *api) explanation(w http.ResponseWriter, r *http.Request) {
	d, ok := a.decision(w, r)
	if !ok {
		return
	}
	if d.ExplainRun == "" || a.Reviewer == nil {
		notFound(w)
		return
	}
	ans, err := a.Reviewer.Answer(r.Context(), d.ExplainRun)
	if err != nil {
		a.fail(w, http.StatusBadGateway, "the agent", err)
		return
	}
	out := map[string]string{"run_id": d.ExplainRun, "status": "running"}
	switch {
	case ans.Failed:
		out["status"] = "failed"
	case ans.Done:
		out["status"], out["text"], out["model"] = "done", ans.Text, ans.Model
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *api) decision(w http.ResponseWriter, r *http.Request) (*domain.Decision, bool) {
	id, ok := pathID(w, r)
	if !ok {
		return nil, false
	}
	d, err := a.Explanations.Decision(r.Context(), id)
	if errors.Is(err, ports.ErrNotFound) {
		notFound(w)
		return nil, false
	}
	if err != nil {
		a.fail(w, http.StatusInternalServerError, "history", err)
		return nil, false
	}
	return d, true
}
