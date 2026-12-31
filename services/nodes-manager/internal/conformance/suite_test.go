// Package conformance holds the checks every kind of cluster must pass
// before Plimsoll may change its nodes: capabilities, expand, hold, shrink,
// and what happens when the cloud has no capacity. The same checks run
// against a fake engine for each kind (engine_test.go) and, through
// TestRealCluster, against a real one.
package conformance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// How a pool is resized. It is worked out from the snapshot exactly as
// Plimsoll's Guard does (plimsoll/internal/application/guard.go, methodFor).
const (
	byPlaceholders = "placeholders"
	byGroupSize    = "group_size"
	byNothing      = "nothing"
)

// target is a pool to check, on a server to check it through.
type target struct {
	url, token          string
	cluster, kind, pool string
	tenant              bool

	// What the cluster should turn out to be.
	distribution, method, hold string

	// step moves a fake engine on; on a real cluster it waits.
	step    func()
	timeout time.Duration
	// noCapacity makes the cloud run out (fakes only).
	noCapacity func(bool)
}

func (tg *target) call(t *testing.T, method, path string, body, out any) int {
	t.Helper()
	var in io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		in = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, tg.url+"/api/v1/capacity/clusters/"+tg.cluster+path, in)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(path, "/drains/") {
		req.URL.Path = strings.Replace(req.URL.Path, "/clusters/"+tg.cluster, "", 1)
	}
	req.Header.Set("Authorization", "Bearer "+tg.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s %s: %d %.300s", method, path, resp.StatusCode, b)
	if out != nil && resp.StatusCode/100 == 2 {
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode
}

func (tg *target) snapshot(t *testing.T) (entity.CapacitySnapshot, entity.CapacityPool) {
	t.Helper()
	var r struct {
		Snapshot entity.CapacitySnapshot `json:"snapshot"`
	}
	if code := tg.call(t, http.MethodGet, "/snapshot", nil, &r); code != http.StatusOK {
		t.Fatalf("snapshot: %d", code)
	}
	for _, p := range r.Snapshot.Pools {
		if p.Kind == tg.kind && p.Name == tg.pool {
			return r.Snapshot, p
		}
	}
	t.Fatalf("no %s pool %q in %+v", tg.kind, tg.pool, r.Snapshot.Pools)
	return r.Snapshot, entity.CapacityPool{}
}

// until steps the cluster on until the pool is as wanted.
func (tg *target) until(t *testing.T, what string, ok func(entity.CapacityPool) bool) entity.CapacityPool {
	t.Helper()
	end := time.Now().Add(tg.timeout)
	for {
		_, p := tg.snapshot(t)
		if ok(p) {
			return p
		}
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s: %+v", what, p)
		}
		tg.step()
	}
}

func methodOf(c entity.ClusterCapabilities, p entity.CapacityPool, tenant bool) string {
	switch {
	case p.Kind == entity.PoolKarpenter && c.Karpenter:
		return byPlaceholders
	case p.Kind == entity.PoolNodeGroup && c.ClusterAutoscaler && (p.Autoscaled == nil || *p.Autoscaled):
		return byPlaceholders
	case p.Kind == entity.PoolNodeGroup && c.NodeGroups && !tenant:
		return byGroupSize
	}
	return byNothing
}

func (tg *target) poolPath(what string) string { return "/" + what + "/" + tg.kind + "/" + tg.pool }

func (tg *target) placeholders(t *testing.T, replicas int, p entity.CapacityPool) int {
	t.Helper()
	n := int64(max(p.SchedulableNodes, 1))
	// Over half of a node each, so no two share one.
	return tg.call(t, http.MethodPut, tg.poolPath("headroom"), map[string]any{
		"replicas": replicas, "reason": "conformance",
		"pod_cpu_millis":   p.Allocatable.CPUMillis / n * 6 / 10,
		"pod_memory_bytes": p.Allocatable.MemoryBytes / n / 10,
	}, nil)
}

// run checks the pool and leaves it as it was.
func run(t *testing.T, tg *target) {
	snap, start := tg.snapshot(t)
	tg.checkCapabilities(t, snap, start)
	if t.Failed() {
		return
	}
	if start.SchedulableNodes == 0 {
		t.Fatal("the pool needs at least one node to start from")
	}
	// Whatever happens, hold nothing and ask for nothing afterwards.
	t.Cleanup(func() {
		if tg.method != byPlaceholders {
			return
		}
		for _, c := range []struct {
			method, path string
			body         any
		}{
			{http.MethodPut, tg.poolPath("headroom"), map[string]any{"replicas": 0, "reason": "conformance: done"}},
			{http.MethodDelete, tg.poolPath("holds"), nil},
		} {
			tg.clean(t, c.method, c.path, c.body)
		}
	})

	switch tg.method {
	case byNothing:
		tg.checkNothingCanChange(t, start)
	case byPlaceholders:
		tg.checkPlaceholders(t, start)
	case byGroupSize:
		tg.checkGroupSize(t, start)
	}
}

// clean is call without the test's context, which has ended by then.
func (tg *target) clean(t *testing.T, method, path string, body any) {
	b, _ := json.Marshal(body)
	req, err := http.NewRequest(method, tg.url+"/api/v1/capacity/clusters/"+tg.cluster+path, bytes.NewReader(b)) //nolint:noctx // see above
	if err != nil {
		t.Error(err)
		return
	}
	req.Header.Set("Authorization", "Bearer "+tg.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Errorf("cleaning up: %v", err)
		return
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotImplemented {
		t.Errorf("cleaning up: %s %s: %d", method, path, resp.StatusCode)
	}
}

func (tg *target) checkCapabilities(t *testing.T, s entity.CapacitySnapshot, p entity.CapacityPool) {
	if !s.Complete {
		t.Errorf("the snapshot is incomplete, so nothing could ever shrink: %v", s.Warnings)
	}
	if s.Capabilities.Distribution != tg.distribution {
		t.Errorf("distribution %q, want %q", s.Capabilities.Distribution, tg.distribution)
	}
	if m := methodOf(s.Capabilities, p, tg.tenant); m != tg.method {
		t.Errorf("resized by %s, want %s: %+v, pool %+v", m, tg.method, s.Capabilities, p)
	}
	if p.Allocatable.CPUMillis <= 0 || p.Allocatable.MemoryBytes <= 0 {
		t.Errorf("no allocatable capacity: %+v", p)
	}
}

func (tg *target) checkPlaceholders(t *testing.T, start entity.CapacityPool) {
	// Expand: one placeholder more than there are nodes needs a new node.
	want := start.Nodes + 1
	if code := tg.placeholders(t, want, start); code != http.StatusOK {
		t.Fatalf("setting placeholders: %d", code)
	}
	grown := tg.until(t, "a new node with room for every placeholder", func(p entity.CapacityPool) bool {
		return p.SchedulableNodes >= want && p.HeadroomPending == 0 && p.Headroom.Pods == int64(want)
	})
	if grown.Demand != start.Demand {
		t.Errorf("placeholders count as demand: %+v, was %+v", grown.Demand, start.Demand)
	}
	// The same again changes nothing, and only_raise never lowers.
	if code := tg.placeholders(t, want, start); code != http.StatusOK {
		t.Errorf("repeating it: %d", code)
	}
	if code := tg.call(t, http.MethodPut, tg.poolPath("headroom"), map[string]any{"replicas": 1, "pod_cpu_millis": 1,
		"pod_memory_bytes": 1 << 20, "only_raise": true, "reason": "conformance"}, nil); code != http.StatusConflict {
		t.Errorf("lowering with only_raise: %d, want 409", code)
	}

	// Hold: with the placeholders gone the nodes stay, until it ends.
	held := tg.checkHold(t)
	if held {
		if code := tg.placeholders(t, 0, start); code != http.StatusOK {
			t.Fatalf("lowering placeholders: %d", code)
		}
		for range 5 {
			tg.step()
		}
		if _, p := tg.snapshot(t); p.Nodes < grown.Nodes {
			t.Errorf("%d node(s) went during a hold", grown.Nodes-p.Nodes)
		}
		tg.checkRelease(t)
	}

	// Shrink: the new node goes.
	if code := tg.placeholders(t, 0, start); code != http.StatusOK {
		t.Fatalf("lowering placeholders: %d", code)
	}
	tg.until(t, "the spare node to go", func(p entity.CapacityPool) bool { return p.Nodes < grown.Nodes && p.Headroom.Pods == 0 })
	if tg.noCapacity == nil {
		return
	}
	tg.until(t, "the pool to be as it was", func(p entity.CapacityPool) bool { return p.Nodes == start.Nodes })

	// No capacity: the shortage shows, nothing breaks, and it can be undone.
	tg.noCapacity(true)
	if code := tg.placeholders(t, want, start); code != http.StatusOK {
		t.Fatalf("setting placeholders: %d", code)
	}
	for range 5 {
		tg.step()
	}
	s, p := tg.snapshot(t)
	if !s.Complete || p.Nodes != start.Nodes || p.HeadroomPending != 1 || len(s.Pending) != 0 {
		t.Errorf("out of capacity: complete %v, pending %v, %+v", s.Complete, s.Pending, p)
	}
	tg.noCapacity(false)
	tg.until(t, "the node once there is capacity again", func(p entity.CapacityPool) bool { return p.SchedulableNodes == want })
}

// checkHold reports whether the hold is kept by something.
func (tg *target) checkHold(t *testing.T) bool {
	t.Helper()
	var r struct {
		Method string    `json:"method"`
		Until  time.Time `json:"until"`
	}
	code := tg.call(t, http.MethodPut, tg.poolPath("holds"), map[string]any{"minutes": 60, "reason": "conformance"}, &r)
	if tg.hold == "" { // only keeping the placeholders holds the nodes
		if code != http.StatusNotImplemented {
			t.Errorf("hold: %d, want 501", code)
		}
		return false
	}
	if code != http.StatusOK || r.Method != tg.hold {
		t.Errorf("hold: %d by %q, want by %q", code, r.Method, tg.hold)
		return false
	}
	if left := time.Until(r.Until); tg.hold != "not_needed" && (left < 29*time.Minute || left > 62*time.Minute) {
		t.Errorf("the hold ends in %s, want about an hour", left)
	}
	return tg.hold != "not_needed"
}

func (tg *target) checkRelease(t *testing.T) {
	t.Helper()
	for _, want := range []bool{true, false} { // the second time there is none
		var r struct {
			Released bool `json:"released"`
		}
		if code := tg.call(t, http.MethodDelete, tg.poolPath("holds"), nil, &r); code != http.StatusOK || r.Released != want {
			t.Errorf("release: %d, released %v, want %v", code, r.Released, want)
		}
	}
}

func (tg *target) checkGroupSize(t *testing.T, start entity.CapacityPool) {
	group := "/nodegroups/" + tg.pool
	raise := func(n int) (int, bool) {
		var r struct {
			Changed bool `json:"changed"`
		}
		code := tg.call(t, http.MethodPost, group+"/raise", map[string]any{"desired": n, "reason": "conformance"}, &r)
		return code, r.Changed
	}
	remove := func() (int, *entity.Drain) {
		d := &entity.Drain{}
		return tg.call(t, http.MethodPost, group+"/remove-node", map[string]any{"reason": "conformance"}, d), d
	}

	want := start.Nodes + 1
	if code, changed := raise(want); code != http.StatusOK || !changed {
		t.Fatalf("raise: %d, changed %v", code, changed)
	}
	tg.until(t, "the new node", func(p entity.CapacityPool) bool { return p.SchedulableNodes == want })
	if code, changed := raise(want); code != http.StatusOK || changed {
		t.Errorf("raising it again: %d, changed %v", code, changed)
	}
	if code, _ := raise(start.Nodes); code != http.StatusConflict {
		t.Errorf("raise used to lower: %d, want 409", code)
	}
	tg.checkHold(t)

	code, d := remove()
	if code != http.StatusAccepted {
		t.Fatalf("remove-node: %d", code)
	}
	end := time.Now().Add(tg.timeout)
	for d.Status == entity.DrainRunning {
		if time.Now().After(end) {
			t.Fatalf("the drain didn't end: %+v", d)
		}
		tg.step()
		if code := tg.call(t, http.MethodGet, "/drains/"+d.ID, nil, d); code != http.StatusOK {
			t.Fatalf("drain: %d", code)
		}
	}
	if d.Status != entity.DrainSucceeded {
		t.Fatalf("the drain ended %s: %s", d.Status, d.Message)
	}
	after := tg.until(t, "the node to go, and its pods to run again", func(p entity.CapacityPool) bool {
		return p.Nodes == start.Nodes && p.Demand == start.Demand
	})
	if after.SchedulableNodes != start.SchedulableNodes {
		t.Errorf("%d schedulable node(s), want %d", after.SchedulableNodes, start.SchedulableNodes)
	}
	if tg.noCapacity == nil {
		return
	}

	// No capacity: while the group is short of nodes, none may be removed.
	tg.noCapacity(true)
	if code, _ := raise(want); code != http.StatusOK {
		t.Fatalf("raise: %d", code)
	}
	for range 5 {
		tg.step()
	}
	if s, p := tg.snapshot(t); !s.Complete || p.Nodes != start.Nodes {
		t.Errorf("out of capacity: complete %v, %+v", s.Complete, p)
	}
	if code, _ := remove(); code != http.StatusConflict {
		t.Errorf("removing from a group short of nodes: %d, want 409", code)
	}
	tg.noCapacity(false)
	tg.until(t, "the node once there is capacity again", func(p entity.CapacityPool) bool { return p.SchedulableNodes == want })
}

// checkNothingCanChange: the pool is out of reach, and says so.
func (tg *target) checkNothingCanChange(t *testing.T, start entity.CapacityPool) {
	group := "/nodegroups/" + tg.pool
	for path, body := range map[string]any{
		group + "/raise":       map[string]any{"desired": start.Nodes + 1, "reason": "conformance"},
		group + "/remove-node": map[string]any{"reason": "conformance"},
	} {
		if code := tg.call(t, http.MethodPost, path, body, nil); code != http.StatusNotImplemented {
			t.Errorf("%s: %d, want 501", path, code)
		}
	}
	if _, p := tg.snapshot(t); p.Nodes != start.Nodes {
		t.Errorf("%d node(s), was %d", p.Nodes, start.Nodes)
	}
}

func (tg *target) String() string { return fmt.Sprintf("%s %s/%s", tg.cluster, tg.kind, tg.pool) }
