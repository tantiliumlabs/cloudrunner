package gcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

// cloud is a small Google: one project, its clusters and instance groups.
type cloud struct {
	clusters string
	sizes    map[string]int // zone/group -> targetSize
	calls    []string       // every change asked for
	bodies   []map[string]any
	fail     func(path string) (int, string)
}

const migs = "https://www.googleapis.com/compute/v1/projects/p1/zones/"

func newCloud() *cloud {
	return &cloud{
		sizes: map[string]int{"europe-west1-b/gke-prod-web-1a2b-grp": 2, "europe-west1-c/gke-prod-web-3c4d-grp": 1, "europe-west1-b/gke-prod-fixed-5e6f-grp": 2},
		clusters: `{"clusters":[
		 {"name":"prod","location":"europe-west1","endpoint":"192.0.2.9","nodePools":[{"name":"web"}]},
		 {"name":"prod","location":"europe-west1","endpoint":"203.0.113.3",
		  "controlPlaneEndpointsConfig":{"dnsEndpointConfig":{"endpoint":"gke-abc.europe-west1.gke.goog"},"ipEndpointsConfig":{"privateEndpoint":"10.0.0.2"}},
		  "nodePools":[
		   {"name":"web","status":"RUNNING","locations":["europe-west1-b","europe-west1-c"],
		    "autoscaling":{"enabled":true,"minNodeCount":1,"maxNodeCount":4,"locationPolicy":"BALANCED"},
		    "config":{"machineType":"e2-standard-4","spot":true,"resourceLabels":{"goog-terraform-provisioned":"true"}},
		    "instanceGroupUrls":["` + migs + `europe-west1-b/instanceGroupManagers/gke-prod-web-1a2b-grp","` + migs + `europe-west1-c/instanceGroupManagers/gke-prod-web-3c4d-grp"]},
		   {"name":"fixed","status":"RUNNING","locations":["europe-west1-b"],"config":{"machineType":"n2-standard-8","resourceLabels":{"kubeopera-protected":"true"}},
		    "instanceGroupUrls":["` + migs + `europe-west1-b/instanceGroupManagers/gke-prod-fixed-5e6f-grp"]},
		   {"name":"upgrading","status":"RECONCILING"}]},
		 {"name":"auto","location":"europe-west1","endpoint":"203.0.113.5","autopilot":{"enabled":true}}]}`,
	}
}

func (c *cloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if c.fail != nil {
		if code, body := c.fail(p); code != 0 {
			w.WriteHeader(code)
			_, _ = fmt.Fprint(w, body)
			return
		}
	}
	if p == "/gke/projects/p1/locations/-/clusters" {
		_, _ = fmt.Fprint(w, c.clusters)
		return
	}
	if strings.HasSuffix(p, ":setAutoscaling") {
		c.change(r, p)
		return
	}
	zone, rest, ok := strings.Cut(strings.TrimPrefix(p, "/compute/projects/p1/zones/"), "/instanceGroupManagers/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	name, verb, _ := strings.Cut(rest, "/")
	key := zone + "/" + name
	switch verb {
	case "":
		_, _ = fmt.Fprintf(w, `{"targetSize":%d}`, c.sizes[key])
	case "listManagedInstances":
		// One per page, to prove the pages are followed.
		at, _ := strconv.Atoi(r.URL.Query().Get("pageToken"))
		next := ""
		if at+1 < c.sizes[key] {
			next = strconv.Itoa(at + 1)
		}
		_, _ = fmt.Fprintf(w, `{"managedInstances":[{"instance":"%s%s/instances/%s-%d","instanceStatus":"RUNNING","currentAction":"NONE"}],"nextPageToken":%q}`,
			migs, zone, strings.TrimSuffix(name, "-grp"), at, next)
	case "resize":
		c.change(r, key+" "+r.URL.Query().Get("size"))
	case "deleteInstances":
		c.change(r, key+" delete")
	default:
		http.NotFound(w, r)
	}
}

func (c *cloud) change(r *http.Request, what string) {
	c.calls = append(c.calls, what)
	var b map[string]any
	_ = json.NewDecoder(r.Body).Decode(&b)
	c.bodies = append(c.bodies, b)
}

func provider(t *testing.T, c *cloud) *Provider {
	t.Helper()
	srv := httptest.NewServer(c)
	t.Cleanup(srv.Close)
	p := New("p1")
	p.signIn = func(context.Context) (*rest, error) {
		return &rest{http: srv.Client(), gke: srv.URL + "/gke/", compute: srv.URL + "/compute/"}, nil
	}
	return p
}

var prod = port.ClusterScope{ClusterID: "c1", ClusterName: "our production", Provider: "gcp", APIServer: "https://203.0.113.3:443"}

func TestListsTheClustersPools(t *testing.T) {
	c := newCloud()
	c.clusters = strings.Replace(c.clusters, `,
		   {"name":"upgrading","status":"RECONCILING"}`, "", 1)
	got, err := provider(t, c).List(t.Context(), prod)
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v, %v", got, err)
	}
	fixed, web := got[0], got[1]
	if web.ID != "web" || web.Min != 2 || web.Max != 8 || web.Desired != 3 || web.Current != 3 || !web.AutoscalerManaged || web.NoLimits || !web.TerraformManaged {
		t.Errorf("web = %+v", web)
	}
	if len(web.Instances) != 3 || web.Instances[1].ID != "gke-prod-web-1a2b-1" || web.Instances[2].Zone != "europe-west1-c" || web.Instances[0].CapacityType != "spot" {
		t.Errorf("instances = %+v", web.Instances)
	}
	if !fixed.NoLimits || fixed.AutoscalerManaged || !fixed.Protected || fixed.InstanceTypes[0] != "n2-standard-8" {
		t.Errorf("fixed = %+v", fixed)
	}
}

func TestFindsTheClusterByItsAPIServer(t *testing.T) {
	p := provider(t, newCloud())
	for name, c := range map[string]struct {
		scope port.ClusterScope
		want  error
	}{
		"public address":         {prod, nil},
		"private address":        {port.ClusterScope{APIServer: "https://10.0.0.2"}, nil},
		"DNS address":            {port.ClusterScope{APIServer: "https://GKE-abc.europe-west1.gke.goog"}, nil},
		"same name, other place": {port.ClusterScope{ClusterName: "prod", APIServer: "https://1.1.1.1"}, port.ErrNotSupported},
		"autopilot":              {port.ClusterScope{APIServer: "https://203.0.113.5"}, port.ErrNotSupported},
		"no such name":           {port.ClusterScope{ClusterName: "nope"}, port.ErrNotSupported},
		"nothing known":          {port.ClusterScope{}, port.ErrNotSupported},
	} {
		if _, err := p.Get(t.Context(), c.scope, "fixed"); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	if _, err := New("").List(t.Context(), prod); !errors.Is(err, port.ErrNotConfigured) {
		t.Errorf("no project: %v", err)
	}
	c := newCloud()
	c.clusters = `{"missingZones":["europe-west1-b"]}`
	if _, err := provider(t, c).List(t.Context(), prod); err == nil || errors.Is(err, port.ErrNotSupported) {
		t.Errorf("a partial list must be an error, not an answer: %v", err)
	}
}

func TestSetSize(t *testing.T) {
	for name, c := range map[string]struct {
		pool   string
		change entity.SizeChange
		calls  []string
		want   error
	}{
		"up, smallest zone first":   {"web", entity.SizeChange{Desired: new(4)}, []string{"europe-west1-c/gke-prod-web-3c4d-grp 2"}, nil},
		"up in both":                {"web", entity.SizeChange{Desired: new(6)}, []string{"europe-west1-b/gke-prod-web-1a2b-grp 3", "europe-west1-c/gke-prod-web-3c4d-grp 3"}, nil},
		"down, largest zone":        {"web", entity.SizeChange{Desired: new(2)}, []string{"europe-west1-b/gke-prod-web-1a2b-grp 1"}, nil},
		"limits":                    {"web", entity.SizeChange{Max: new(10)}, []string{"/gke/projects/p1/locations/europe-west1/clusters/prod/nodePools/web:setAutoscaling"}, nil},
		"limits not split by zones": {"web", entity.SizeChange{Max: new(9)}, nil, port.ErrInvalid},
		"limits without autoscaler": {"fixed", entity.SizeChange{Max: new(9)}, nil, port.ErrInvalid},
		"during an upgrade":         {"upgrading", entity.SizeChange{Desired: new(1)}, nil, port.ErrConflict},
		"no such pool":              {"nope", entity.SizeChange{Desired: new(1)}, nil, port.ErrNodeGroupNotFound},
	} {
		cl := newCloud()
		err := provider(t, cl).SetSize(t.Context(), prod, c.pool, c.change)
		if !errors.Is(err, c.want) || !reflect.DeepEqual(cl.calls, c.calls) {
			t.Errorf("%s: %v, calls %v", name, err, cl.calls)
		}
		if name == "limits" {
			a := cl.bodies[0]["autoscaling"].(map[string]any)
			if a["maxNodeCount"] != 5.0 || a["minNodeCount"] != 1.0 || a["locationPolicy"] != "BALANCED" || a["enabled"] != true {
				t.Errorf("autoscaling = %v", a)
			}
		}
	}
}

func TestLimitsForTheWholePool(t *testing.T) {
	c := newCloud()
	c.clusters = strings.Replace(c.clusters, `"minNodeCount":1,"maxNodeCount":4`, `"totalMinNodeCount":1,"totalMaxNodeCount":7`, 1)
	p := provider(t, c)
	g, err := p.Get(t.Context(), prod, "web")
	if err != nil || g.Min != 1 || g.Max != 7 {
		t.Fatalf("%+v, %v", g, err)
	}
	if err := p.SetSize(t.Context(), prod, "web", entity.SizeChange{Min: new(3)}); err != nil {
		t.Fatal(err)
	}
	if a := c.bodies[0]["autoscaling"].(map[string]any); a["totalMinNodeCount"] != 3.0 || a["totalMaxNodeCount"] != 7.0 {
		t.Errorf("autoscaling = %v", a)
	}
}

func TestRemoveDeletesExactlyThatInstance(t *testing.T) {
	c := newCloud()
	p := provider(t, c)
	if err := p.RemoveInstance(t.Context(), prod, "web", "gke-prod-web-3c4d-0"); err != nil {
		t.Fatal(err)
	}
	want := []any{migs + "europe-west1-c/instances/gke-prod-web-3c4d-0"}
	if !reflect.DeepEqual(c.calls, []string{"europe-west1-c/gke-prod-web-3c4d-grp delete"}) || !reflect.DeepEqual(c.bodies[0]["instances"], want) {
		t.Errorf("calls %v, bodies %v", c.calls, c.bodies)
	}
	if err := p.RemoveInstance(t.Context(), prod, "web", "gke-prod-fixed-5e6f-0"); !errors.Is(err, port.ErrInvalid) || len(c.calls) != 1 {
		t.Errorf("another pool's instance: %v, calls %v", err, c.calls)
	}
}

func TestErrors(t *testing.T) {
	for name, c := range map[string]struct {
		code int
		body string
		want error
	}{
		"no right":          {403, `{"error":{"message":"missing permission container.clusters.list"}}`, port.ErrForbidden},
		"busy":              {400, `{"error":{"status":"FAILED_PRECONDITION","message":"incompatible operation"}}`, port.ErrConflict},
		"bad request":       {400, `{"error":{"message":"bad"}}`, port.ErrInvalid},
		"not signed in":     {401, ``, port.ErrNotConfigured},
		"asked too often":   {403, `{"error":{"errors":[{"reason":"rateLimitExceeded"}],"message":"slow down"}}`, nil},
		"google is broken":  {503, `<html>`, nil},
		"changed meanwhile": {409, `{"error":{"message":"conflict"}}`, port.ErrConflict},
	} {
		cl := newCloud()
		cl.fail = func(string) (int, string) { return c.code, c.body }
		_, err := provider(t, cl).List(t.Context(), prod)
		if err == nil || (c.want != nil && !errors.Is(err, c.want)) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
		if c.want == nil {
			for _, e := range []error{port.ErrForbidden, port.ErrNotConfigured, port.ErrNotSupported, port.ErrInvalid} {
				if errors.Is(err, e) {
					t.Errorf("%s reads as %v", name, e)
				}
			}
		}
	}
}

func TestSpread(t *testing.T) {
	for _, c := range []struct {
		in    []int
		total int
		want  []int
	}{
		{[]int{3, 0, 0}, 5, []int{3, 1, 1}},
		{[]int{3, 0, 0}, 4, []int{3, 1, 0}},
		{[]int{4, 1}, 2, []int{1, 1}},
		{[]int{2, 2}, 4, []int{2, 2}},
		{[]int{1}, 0, []int{0}},
	} {
		if got := spread(c.in, c.total); !reflect.DeepEqual(got, c.want) {
			t.Errorf("spread(%v, %d) = %v, want %v", c.in, c.total, got, c.want)
		}
	}
}
