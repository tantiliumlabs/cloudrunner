package http

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
)

// value is one limit as Plimsoll uses it, and where it comes from: page
// (the Capacity page), git (the settings resources), default, automatic
// (nodes-manager's list price) or none. Value is null for none.
type value struct {
	Value  any    `json:"value"`
	Source string `json:"source"`
	// Note says more, such as which price list or why there is no price.
	Note string `json:"note,omitempty"`
}

type poolLimitsView struct {
	Pool           string        `json:"pool"`
	MinNodes       value         `json:"min_nodes"`
	NodeHourlyCost value         `json:"node_hourly_cost"`
	Page           domain.Limits `json:"page"`
}

type limitsView struct {
	Cluster         string           `json:"cluster"`
	MaxNodes        value            `json:"max_nodes"`
	MaxNodesPerHour value            `json:"max_nodes_per_hour"`
	MaxHourlyCost   value            `json:"max_hourly_cost"`
	Page            domain.Limits    `json:"page"`
	Pools           []poolLimitsView `json:"pools"`
	// PricesKnown is false when nodes-manager's snapshot couldn't be read:
	// automatic prices are missing then.
	PricesKnown bool `json:"prices_known"`
}

const snapshotWait = 20 * time.Second

func intValue(page *int, git int, def value) value {
	switch {
	case page != nil:
		return value{Value: *page, Source: "page"}
	case git > 0:
		return value{Value: git, Source: "git"}
	}
	return def
}

func costValue(page *float64, git float64) value {
	switch {
	case page != nil:
		return value{Value: *page, Source: "page"}
	case git > 0:
		return value{Value: git, Source: "git"}
	}
	return value{Source: "none"}
}

// showLimits leaves out who set them when a tenant looks at someone
// else's change: that may be staff.
func (p person) showLimits(l domain.Limits) domain.Limits {
	if !p.staff() && l.By != p.email {
		l.By = ""
	}
	return l
}

func (a *api) limitsOf(ctx context.Context, who person, cluster string) (limitsView, bool) {
	s, err := a.Settings.Settings(ctx)
	if err != nil {
		a.Log.Warn("reading settings for limits", zap.Error(err))
	}
	if s.ReadAt.IsZero() {
		return limitsView{}, false
	}
	git, page := s.GitPolicy(cluster), s.PageLimits(cluster, "")
	v := limitsView{Cluster: cluster, Page: who.showLimits(page), Pools: []poolLimitsView{},
		MaxNodes:        intValue(page.MaxNodes, git.MaxNodes, value{Source: "none"}),
		MaxNodesPerHour: intValue(page.MaxNodesPerHour, git.MaxNodesPerHour, value{Value: domain.DefaultMaxNodesPerHour, Source: "default"}),
		MaxHourlyCost:   costValue(page.MaxHourlyCost, git.MaxHourlyCost),
	}

	sctx, cancel := context.WithTimeout(ctx, snapshotWait)
	defer cancel()
	snap, err := a.NodesManager.Snapshot(sctx, cluster)
	if err != nil || snap == nil {
		a.Log.Warn("snapshot for limits", zap.String("cluster", cluster), zap.Error(err))
		snap = &domain.Snapshot{}
	} else {
		v.PricesKnown = true
	}

	// Every pool anything knows of.
	var names []string
	add := func(n string) {
		if n != "" && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	for _, p := range snap.Pools {
		add(p.Name)
	}
	if keys, err := a.History.Pools(ctx); err == nil {
		for _, k := range keys {
			if k.Cluster == cluster {
				add(k.Pool)
			}
		}
	}
	for _, p := range s.Profiles {
		if p.Cluster == cluster {
			add(p.Pool)
		}
	}
	for _, l := range s.Limits {
		if l.Cluster == cluster {
			add(l.Pool)
		}
	}
	slices.Sort(names)

	for _, name := range names {
		k := domain.PoolKey{Cluster: cluster, Pool: name}
		pl, gp := s.PageLimits(cluster, name), s.GitProfile(k)
		pool, ok := snap.Pool(name)
		if !ok {
			pool = domain.Pool{Name: name}
		}
		pv := poolLimitsView{Pool: name, Page: who.showLimits(pl),
			MinNodes: intValue(pl.MinNodes, gp.MinNodes, value{Value: 0, Source: "none"})}
		switch price := s.PriceOf(cluster, pool); {
		case price.Source == "capacity page":
			pv.NodeHourlyCost = value{Value: price.Node, Source: "page"}
		case price.Source == "git":
			pv.NodeHourlyCost = value{Value: price.Node, Source: "git"}
		case price.Node > 0:
			pv.NodeHourlyCost = value{Value: price.Node, Source: "automatic", Note: price.Source}
		default:
			pv.NodeHourlyCost = value{Source: "none", Note: price.Missing}
		}
		v.Pools = append(v.Pools, pv)
	}
	return v, true
}

func (a *api) limits(w http.ResponseWriter, r *http.Request) {
	v, ok := a.limitsOf(r.Context(), caller(r), chi.URLParam(r, "cluster"))
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "settings unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// limitsBody is what the page sends: every field it sets. A field left
// out or null isn't set on the page, so git's value stands.
type limitsBody struct {
	MaxNodes        *int     `json:"max_nodes"`
	MaxNodesPerHour *int     `json:"max_nodes_per_hour"`
	MaxHourlyCost   *float64 `json:"max_hourly_cost"`
	MinNodes        *int     `json:"min_nodes"`
	NodeHourlyCost  *float64 `json:"node_hourly_cost"`
}

func (a *api) setLimits(w http.ResponseWriter, r *http.Request) {
	var b limitsBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	p := caller(r)
	l := domain.Limits{Cluster: chi.URLParam(r, "cluster"), Pool: chi.URLParam(r, "pool"),
		MaxNodes: b.MaxNodes, MaxNodesPerHour: b.MaxNodesPerHour, MaxHourlyCost: b.MaxHourlyCost,
		MinNodes: b.MinNodes, NodeHourlyCost: b.NodeHourlyCost,
		By: p.email, At: time.Now().UTC(), Staff: p.staff()}
	if err := l.Validate(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	old, err := a.Limits.SetLimits(r.Context(), l)
	if err != nil {
		a.fail(w, http.StatusInternalServerError, "limits", err)
		return
	}
	nb, _ := json.Marshal(l)
	ob, _ := json.Marshal(old)
	a.Log.Info("limits set on the page", zap.String("cluster", l.Cluster), zap.String("pool", l.Pool),
		zap.String("user", p.id), zap.ByteString("old", ob), zap.ByteString("new", nb))
	v, ok := a.limitsOf(r.Context(), p, l.Cluster)
	if !ok {
		// Stored; the settings will show it once readable.
		writeJSON(w, http.StatusOK, map[string]any{"cluster": l.Cluster, "saved": true})
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (a *api) limitHistory(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	cs, err := a.Limits.LimitChanges(r.Context(), chi.URLParam(r, "cluster"), n)
	if err != nil {
		a.fail(w, http.StatusInternalServerError, "limits", err)
		return
	}
	p := caller(r)
	for i := range cs {
		if !p.staff() && cs[i].By != p.email {
			cs[i].By, cs[i].Old.By, cs[i].New.By = "", "", ""
		}
	}
	writeJSON(w, http.StatusOK, cs)
}
