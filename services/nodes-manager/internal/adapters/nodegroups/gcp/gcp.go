// Package gcp serves node groups backed by GKE node pools. A pool is one
// managed instance group per zone. Limits are set through the GKE API; size
// is set on the instance groups, as GKE's own autoscaler does, because GKE's
// API only knows a size that is the same in every zone.
package gcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

// Resource labels on a node pool. Google allows no "/" or capitals in them,
// so these aren't spelled like the AWS ones.
const (
	protectedLabel = "kubeopera-protected"
	limitsLabel    = "kubeopera-limits-managed-by"
	terraformLabel = "goog-terraform-provisioned" // set by Google's own provider
)

// Provider implements port.NodeGroupProvider for GKE.
type Provider struct {
	project string
	signIn  func(context.Context) (*rest, error)

	mu  sync.Mutex
	api *rest
}

// New returns a provider for the GKE clusters of one project.
func New(project string) *Provider { return &Provider{project: project, signIn: signIn} }

func (p *Provider) Provider() string { return "gcp" }

func (p *Provider) client(ctx context.Context) (*rest, error) {
	if p.project == "" {
		return nil, fmt.Errorf("%w: set GCP_PROJECT_ID", port.ErrNotConfigured)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.api == nil {
		c, err := p.signIn(ctx)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", port.ErrNotConfigured, err)
		}
		p.api = c
	}
	return p.api, nil
}

type cluster struct {
	Name      string `json:"name"`
	Location  string `json:"location"`
	Endpoint  string `json:"endpoint"`
	Autopilot struct {
		Enabled bool `json:"enabled"`
	} `json:"autopilot"`
	ControlPlaneEndpointsConfig struct {
		DNS struct {
			Endpoint string `json:"endpoint"`
		} `json:"dnsEndpointConfig"`
		IP struct {
			Private string `json:"privateEndpoint"`
			Public  string `json:"publicEndpoint"`
		} `json:"ipEndpointsConfig"`
	} `json:"controlPlaneEndpointsConfig"`
	NodePools []nodePool `json:"nodePools"`
}

type nodePool struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	// Autoscaling is kept whole: setting it replaces all of it, so what
	// this adapter doesn't know must be sent back too.
	Autoscaling       map[string]any `json:"autoscaling"`
	InstanceGroupURLs []string       `json:"instanceGroupUrls"`
	Locations         []string       `json:"locations"`
	Config            struct {
		MachineType    string            `json:"machineType"`
		Spot           bool              `json:"spot"`
		Preemptible    bool              `json:"preemptible"`
		ResourceLabels map[string]string `json:"resourceLabels"`
	} `json:"config"`
}

// zoneGroup is one zone's managed instance group of a pool.
type zoneGroup struct {
	url, zone string
	target    int
	instances []managedInstance
}

type managedInstance struct {
	URL            string `json:"instance"`
	InstanceStatus string `json:"instanceStatus"`
	CurrentAction  string `json:"currentAction"`
}

func (i managedInstance) name() string { return last(i.URL) }

// find returns the GKE cluster behind the scope. It is matched by its API
// server's address, so a cluster of ours that only has the same name is
// never touched.
func (p *Provider) find(ctx context.Context, scope port.ClusterScope) (*rest, *cluster, error) {
	api, err := p.client(ctx)
	if err != nil {
		return nil, nil, err
	}
	var r struct {
		Clusters     []cluster `json:"clusters"`
		MissingZones []string  `json:"missingZones"`
	}
	if err := api.call(ctx, http.MethodGet, api.gke+"projects/"+url.PathEscape(p.project)+"/locations/-/clusters", nil, &r); err != nil {
		return nil, nil, err
	}
	host := ""
	if u, err := url.Parse(scope.APIServer); err == nil {
		host = u.Hostname()
	}
	for i := range r.Clusters {
		c := &r.Clusters[i]
		if !c.is(host, scope) {
			continue
		}
		if c.Autopilot.Enabled {
			return nil, nil, fmt.Errorf("%w: GKE Autopilot manages its own nodes", port.ErrNotSupported)
		}
		return api, c, nil
	}
	if len(r.MissingZones) > 0 {
		return nil, nil, fmt.Errorf("GKE couldn't list the clusters of %s", strings.Join(r.MissingZones, ", "))
	}
	return nil, nil, fmt.Errorf("%w: no GKE cluster in the project has this cluster's API server", port.ErrNotSupported)
}

func (c *cluster) is(host string, scope port.ClusterScope) bool {
	if scope.APIServer != "" {
		e := c.ControlPlaneEndpointsConfig
		for _, a := range []string{c.Endpoint, e.DNS.Endpoint, e.IP.Public, e.IP.Private} {
			if host != "" && strings.EqualFold(a, host) {
				return true
			}
		}
		return false
	}
	return scope.ClusterName != "" && c.Name == scope.ClusterName &&
		(scope.Region == "" || c.Location == scope.Region || strings.HasPrefix(c.Location, scope.Region+"-"))
}

// List returns the cluster's node pools, named as their nodes'
// cloud.google.com/gke-nodepool label names them.
func (p *Provider) List(ctx context.Context, scope port.ClusterScope) ([]entity.NodeGroup, error) {
	api, c, err := p.find(ctx, scope)
	if err != nil {
		return nil, err
	}
	out := []entity.NodeGroup{}
	for i := range c.NodePools {
		zones, err := api.zones(ctx, &c.NodePools[i])
		if err != nil {
			return nil, err
		}
		out = append(out, toNodeGroup(c, &c.NodePools[i], zones))
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out, nil
}

// Get returns one node pool. Google keeps no scaling history to show.
func (p *Provider) Get(ctx context.Context, scope port.ClusterScope, id string) (*entity.NodeGroup, error) {
	_, c, np, zones, err := p.pool(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	g := toNodeGroup(c, np, zones)
	return &g, nil
}

func (p *Provider) pool(ctx context.Context, scope port.ClusterScope, id string) (*rest, *cluster, *nodePool, []zoneGroup, error) {
	api, c, err := p.find(ctx, scope)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	for i := range c.NodePools {
		if c.NodePools[i].Name == id {
			zones, err := api.zones(ctx, &c.NodePools[i])
			return api, c, &c.NodePools[i], zones, err
		}
	}
	return nil, nil, nil, nil, port.ErrNodeGroupNotFound
}

// settled is pool, refused while GKE is changing it (an upgrade replaces
// nodes and sizes the groups itself).
func (p *Provider) settled(ctx context.Context, scope port.ClusterScope, id string) (*rest, *cluster, *nodePool, []zoneGroup, error) {
	api, c, np, zones, err := p.pool(ctx, scope, id)
	if err == nil && np.Status != "RUNNING" && np.Status != "RUNNING_WITH_ERROR" {
		err = fmt.Errorf("%w: %s is %s", port.ErrConflict, id, strings.ToLower(np.Status))
	}
	return api, c, np, zones, err
}

func (r *rest) zones(ctx context.Context, np *nodePool) ([]zoneGroup, error) {
	var out []zoneGroup
	for _, u := range np.InstanceGroupURLs {
		// .../projects/<p>/zones/<z>/instanceGroupManagers/<name>
		_, path, ok := strings.Cut(u, "/projects/")
		parts := strings.Split(path, "/")
		if !ok || len(parts) != 5 || parts[1] != "zones" {
			return nil, fmt.Errorf("node pool %s has an instance group this service can't read: %s", np.Name, u)
		}
		z := zoneGroup{zone: parts[2], url: r.compute + "projects/" + parts[0] + "/zones/" + parts[2] + "/instanceGroupManagers/" + parts[4]}
		var m struct {
			TargetSize int `json:"targetSize"`
		}
		if err := r.call(ctx, http.MethodGet, z.url, nil, &m); err != nil {
			return nil, err
		}
		z.target = m.TargetSize
		for token := ""; ; {
			var page struct {
				ManagedInstances []managedInstance `json:"managedInstances"`
				NextPageToken    string            `json:"nextPageToken"`
			}
			q := ""
			if token != "" {
				q = "?pageToken=" + url.QueryEscape(token)
			}
			if err := r.call(ctx, http.MethodPost, z.url+"/listManagedInstances"+q, nil, &page); err != nil {
				return nil, err
			}
			z.instances = append(z.instances, page.ManagedInstances...)
			if token = page.NextPageToken; token == "" {
				break
			}
		}
		out = append(out, z)
	}
	return out, nil
}

func toNodeGroup(c *cluster, np *nodePool, zones []zoneGroup) entity.NodeGroup {
	g := entity.NodeGroup{
		ID: np.Name, Name: np.Name, Provider: "gcp", Region: c.Location, Zones: np.Locations,
		InstanceTypes: []string{}, Instances: []entity.NodeGroupInstance{},
		Details: map[string]any{"state": np.Status},
	}
	if np.Config.MachineType != "" {
		g.InstanceTypes = append(g.InstanceTypes, np.Config.MachineType)
	}
	if on, _ := np.Autoscaling["enabled"].(bool); on {
		g.AutoscalerManaged = true
		g.Min, g.Max = np.limits(len(zones))
	} else {
		g.NoLimits = true
	}
	l := np.Config.ResourceLabels
	if l[protectedLabel] == "true" {
		g.Protected, g.ProtectedReason = true, "labelled "+protectedLabel+"=true"
	}
	g.LimitsManagedBy, g.TerraformManaged = l[limitsLabel], l[terraformLabel] == "true"
	capacity := "on-demand"
	if np.Config.Spot || np.Config.Preemptible {
		capacity = "spot"
	}
	for _, z := range zones {
		g.Desired += z.target
		for _, i := range z.instances {
			g.Instances = append(g.Instances, entity.NodeGroupInstance{ID: i.name(), NodeName: i.name(),
				InstanceType: np.Config.MachineType, Zone: z.zone, State: i.InstanceStatus, CapacityType: capacity})
			if i.InstanceStatus == "RUNNING" && i.CurrentAction == "NONE" {
				g.Current++
			}
		}
	}
	return g
}

// limits are the whole pool's min and max. GKE keeps them for the pool or
// for each zone.
func (np *nodePool) limits(zones int) (int, int) {
	n := func(k string) int {
		v, _ := np.Autoscaling[k].(float64)
		return int(v)
	}
	if np.total() {
		return n("totalMinNodeCount"), n("totalMaxNodeCount")
	}
	return n("minNodeCount") * zones, n("maxNodeCount") * zones
}

func (np *nodePool) total() bool {
	v, _ := np.Autoscaling["totalMaxNodeCount"].(float64)
	return v > 0
}

// SetSize changes a pool's size, and its min and max when it autoscales.
// New nodes go to the zones with the fewest, and the zones with the most
// give them up.
func (p *Provider) SetSize(ctx context.Context, scope port.ClusterScope, id string, change entity.SizeChange) error {
	api, c, np, zones, err := p.settled(ctx, scope, id)
	if err != nil {
		return err
	}
	if change.Min != nil || change.Max != nil {
		if on, _ := np.Autoscaling["enabled"].(bool); !on {
			return fmt.Errorf("%w: %s doesn't autoscale, so it has no min or max", port.ErrInvalid, id)
		}
		minKey, maxKey, each := "totalMinNodeCount", "totalMaxNodeCount", 1
		if !np.total() {
			minKey, maxKey, each = "minNodeCount", "maxNodeCount", max(len(zones), 1)
		}
		for key, v := range map[string]*int{minKey: change.Min, maxKey: change.Max} {
			if v == nil {
				continue
			}
			if *v%each != 0 {
				return fmt.Errorf("%w: %s keeps its limits per zone, so they must be a multiple of its %d zones", port.ErrInvalid, id, each)
			}
			np.Autoscaling[key] = *v / each
		}
		path := "projects/" + url.PathEscape(p.project) + "/locations/" + c.Location + "/clusters/" + c.Name + "/nodePools/" + np.Name
		if err := api.call(ctx, http.MethodPost, api.gke+path+":setAutoscaling", map[string]any{"autoscaling": np.Autoscaling}, nil); err != nil {
			return err
		}
	}
	if change.Desired == nil {
		return nil
	}
	if len(zones) == 0 {
		return fmt.Errorf("%w: %s has no instance groups", port.ErrConflict, id)
	}
	was := make([]int, len(zones))
	for i := range zones {
		was[i] = zones[i].target
	}
	for i, n := range spread(was, *change.Desired) {
		if n == was[i] {
			continue
		}
		if err := api.call(ctx, http.MethodPost, fmt.Sprintf("%s/resize?size=%d", zones[i].url, n), nil, nil); err != nil {
			return err
		}
	}
	return nil
}

// spread takes the zones' sizes to a total, one node at a time: up in the
// smallest zone, down in the largest. So it never removes in one zone while
// it adds in another.
func spread(sizes []int, total int) []int {
	out, sum := append([]int{}, sizes...), 0
	for _, n := range out {
		sum += n
	}
	for ; sum != total; sum += sign(total - sum) {
		pick := 0
		for i := range out {
			if total > sum && out[i] < out[pick] || total < sum && out[i] > out[pick] {
				pick = i
			}
		}
		out[pick] += sign(total - sum)
	}
	return out
}

func sign(n int) int {
	if n < 0 {
		return -1
	}
	return 1
}

// RemoveInstance deletes one instance, which lowers its zone's size.
func (p *Provider) RemoveInstance(ctx context.Context, scope port.ClusterScope, id, instanceID string) error {
	api, _, _, zones, err := p.settled(ctx, scope, id)
	if err != nil {
		return err
	}
	for _, z := range zones {
		for _, i := range z.instances {
			if i.name() == instanceID {
				return api.call(ctx, http.MethodPost, z.url+"/deleteInstances", map[string]any{"instances": []string{i.URL}}, nil)
			}
		}
	}
	return fmt.Errorf("%w: instance %s is not in %s", port.ErrInvalid, instanceID, id)
}

// ReplaceInstance isn't offered: GKE repairs its own nodes.
func (p *Provider) ReplaceInstance(context.Context, port.ClusterScope, string, string) error {
	return fmt.Errorf("%w: GKE repairs its nodes itself", port.ErrNotSupported)
}

func last(path string) string { return path[strings.LastIndex(path, "/")+1:] }

func errorAs[T error](err error) (T, bool) {
	var t T
	return t, errors.As(err, &t)
}
