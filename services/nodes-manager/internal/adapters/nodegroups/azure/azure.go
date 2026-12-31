// Package azure serves node groups backed by AKS node pools. It works
// through the AKS API, never on the scale sets underneath: AKS puts back
// what is changed behind its back.
package azure

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	aks "github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/containerservice/armcontainerservice/v9"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

// Tags on a node pool. Azure doesn't allow "/" in a tag's name, so these
// aren't spelled like the AWS ones.
const (
	protectedTag = "kubeopera-protected"
	limitsTag    = "kubeopera-limits-managed-by"
	managedByTag = "ManagedBy"
)

// Provider implements port.NodeGroupProvider for AKS.
type Provider struct {
	subscription string
	newFactory   func(subscription string) (*aks.ClientFactory, error)

	mu      sync.Mutex
	factory *aks.ClientFactory
}

// New returns a provider for the AKS clusters of one subscription. It signs
// in as the workload identity or service principal in the environment
// (AZURE_TENANT_ID, AZURE_CLIENT_ID and a federated token or secret).
func New(subscription string) *Provider {
	return &Provider{subscription: subscription, newFactory: func(sub string) (*aks.ClientFactory, error) {
		cred, err := credential()
		if err != nil {
			return nil, err
		}
		return aks.NewClientFactory(sub, cred, &arm.ClientOptions{ClientOptions: policy.ClientOptions{
			// A person or the capacity agent is waiting for the answer.
			Retry: policy.RetryOptions{MaxRetries: 2, RetryDelay: 500 * time.Millisecond},
		}})
	}}
}

func credential() (azcore.TokenCredential, error) {
	if os.Getenv("AZURE_FEDERATED_TOKEN_FILE") != "" {
		return azidentity.NewWorkloadIdentityCredential(nil)
	}
	return azidentity.NewEnvironmentCredential(nil)
}

func (p *Provider) Provider() string { return "azure" }

func (p *Provider) clients() (*aks.ClientFactory, error) {
	if p.subscription == "" {
		return nil, fmt.Errorf("%w: set AZURE_SUBSCRIPTION_ID", port.ErrNotConfigured)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.factory == nil {
		f, err := p.newFactory(p.subscription)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", port.ErrNotConfigured, err)
		}
		p.factory = f
	}
	return p.factory, nil
}

// cluster is where an AKS cluster's node pools are.
type cluster struct {
	f                     *aks.ClientFactory
	group, name, location string
}

// find returns the AKS cluster behind the scope. It is matched by its API
// server's address, so a cluster of ours that only has the same name is
// never touched.
func (p *Provider) find(ctx context.Context, scope port.ClusterScope) (*cluster, error) {
	f, err := p.clients()
	if err != nil {
		return nil, err
	}
	host := ""
	if u, err := url.Parse(scope.APIServer); err == nil {
		host = u.Hostname()
	}
	pager := f.NewManagedClustersClient().NewListPager(nil)
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, mapError(err)
		}
		for _, c := range page.Value {
			if c == nil || c.Properties == nil || !is(c, host, scope) {
				continue
			}
			id, err := arm.ParseResourceID(val(c.ID))
			if err != nil {
				return nil, err
			}
			return &cluster{f: f, group: id.ResourceGroupName, name: id.Name, location: val(c.Location)}, nil
		}
	}
	return nil, fmt.Errorf("%w: no AKS cluster in the subscription has this cluster's API server", port.ErrNotSupported)
}

func is(c *aks.ManagedCluster, host string, scope port.ClusterScope) bool {
	if scope.APIServer != "" {
		for _, n := range []*string{c.Properties.Fqdn, c.Properties.PrivateFQDN, c.Properties.AzurePortalFQDN} {
			if host != "" && strings.EqualFold(val(n), host) {
				return true
			}
		}
		return false
	}
	return scope.ClusterName != "" && strings.EqualFold(val(c.Name), scope.ClusterName) &&
		(scope.Region == "" || strings.EqualFold(val(c.Location), scope.Region))
}

// List returns the cluster's node pools, named as their nodes'
// kubernetes.azure.com/agentpool label names them.
func (p *Provider) List(ctx context.Context, scope port.ClusterScope) ([]entity.NodeGroup, error) {
	c, err := p.find(ctx, scope)
	if err != nil {
		return nil, err
	}
	out := []entity.NodeGroup{}
	pager := c.f.NewAgentPoolsClient().NewListPager(c.group, c.name, nil)
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, mapError(err)
		}
		for _, ap := range page.Value {
			if ap == nil || ap.Properties == nil {
				continue
			}
			g, _, err := c.nodeGroup(ctx, ap)
			if err != nil {
				return nil, err
			}
			out = append(out, *g)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out, nil
}

// Get returns one node pool. AKS keeps no scaling history to show.
func (p *Provider) Get(ctx context.Context, scope port.ClusterScope, id string) (*entity.NodeGroup, error) {
	c, err := p.find(ctx, scope)
	if err != nil {
		return nil, err
	}
	ap, err := c.pool(ctx, id)
	if err != nil {
		return nil, err
	}
	g, _, err := c.nodeGroup(ctx, ap)
	return g, err
}

// SetSize changes a pool's size, and its min and max when it autoscales.
// AKS replaces a pool whole, so it is sent back as it was read, and only if
// nobody changed it in between.
func (p *Provider) SetSize(ctx context.Context, scope port.ClusterScope, id string, change entity.SizeChange) error {
	c, ap, err := p.settled(ctx, scope, id)
	if err != nil {
		return err
	}
	pr := ap.Properties
	if val(pr.Type) == aks.AgentPoolTypeVirtualMachines {
		return fmt.Errorf("%w: %s is a pool of mixed VM sizes, which has no single size to set", port.ErrNotSupported, id)
	}
	if change.Min != nil || change.Max != nil {
		if !val(pr.EnableAutoScaling) {
			return fmt.Errorf("%w: %s doesn't autoscale, so it has no min or max", port.ErrInvalid, id)
		}
		if change.Min != nil {
			pr.MinCount = new(int32(*change.Min))
		}
		if change.Max != nil {
			pr.MaxCount = new(int32(*change.Max))
		}
		// AKS wants the size inside the limits it is given.
		pr.Count = new(min(max(val(pr.Count), val(pr.MinCount)), val(pr.MaxCount)))
	}
	if change.Desired != nil {
		pr.Count = new(int32(*change.Desired))
	}
	_, err = c.f.NewAgentPoolsClient().BeginCreateOrUpdate(ctx, c.group, c.name, id, *ap,
		&aks.AgentPoolsClientBeginCreateOrUpdateOptions{IfMatch: pr.ETag})
	return mapError(err)
}

// RemoveInstance deletes one machine of the pool, which lowers its size.
func (p *Provider) RemoveInstance(ctx context.Context, scope port.ClusterScope, id, instanceID string) error {
	c, ap, err := p.settled(ctx, scope, id)
	if err != nil {
		return err
	}
	_, names, err := c.nodeGroup(ctx, ap)
	if err != nil {
		return err
	}
	machine, ok := names[instanceID]
	if !ok {
		return fmt.Errorf("%w: instance %s is not in %s", port.ErrInvalid, instanceID, id)
	}
	_, err = c.f.NewAgentPoolsClient().BeginDeleteMachines(ctx, c.group, c.name, id,
		aks.AgentPoolDeleteMachinesParameter{MachineNames: []*string{&machine}}, nil)
	return mapError(err)
}

// ReplaceInstance isn't offered: AKS repairs its own nodes.
func (p *Provider) ReplaceInstance(context.Context, port.ClusterScope, string, string) error {
	return fmt.Errorf("%w: AKS repairs its nodes itself", port.ErrNotSupported)
}

// settled returns a pool that no other operation is changing.
func (p *Provider) settled(ctx context.Context, scope port.ClusterScope, id string) (*cluster, *aks.AgentPool, error) {
	c, err := p.find(ctx, scope)
	if err != nil {
		return nil, nil, err
	}
	ap, err := c.pool(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if st := val(ap.Properties.ProvisioningState); st != "Succeeded" {
		return nil, nil, fmt.Errorf("%w: %s is %s", port.ErrConflict, id, strings.ToLower(st))
	}
	if stopped(ap) {
		return nil, nil, fmt.Errorf("%w: %s is stopped", port.ErrConflict, id)
	}
	return c, ap, nil
}

func (c *cluster) pool(ctx context.Context, id string) (*aks.AgentPool, error) {
	r, err := c.f.NewAgentPoolsClient().Get(ctx, c.group, c.name, id, nil)
	if err != nil {
		return nil, mapError(err)
	}
	if r.Properties == nil {
		return nil, port.ErrNodeGroupNotFound
	}
	return &r.AgentPool, nil
}

// nodeGroup also returns the pool's machine names by instance ID.
func (c *cluster) nodeGroup(ctx context.Context, ap *aks.AgentPool) (*entity.NodeGroup, map[string]string, error) {
	pr, name := ap.Properties, val(ap.Name)
	g := &entity.NodeGroup{
		ID: name, Name: name, Provider: "azure", Region: c.location, Zones: strs(pr.AvailabilityZones),
		Desired: int(val(pr.Count)), AutoscalerManaged: val(pr.EnableAutoScaling),
		InstanceTypes: []string{}, Instances: []entity.NodeGroupInstance{},
		Details: map[string]any{"mode": string(val(pr.Mode)), "state": val(pr.ProvisioningState)},
	}
	if g.AutoscalerManaged {
		g.Min, g.Max = int(val(pr.MinCount)), int(val(pr.MaxCount))
	} else {
		g.NoLimits = true
		if val(pr.Mode) == aks.AgentPoolModeSystem {
			g.Min = 1 // AKS keeps a system node
		}
	}
	if v := val(pr.VMSize); v != "" {
		g.InstanceTypes = append(g.InstanceTypes, v)
	}
	capacity := "on-demand"
	if val(pr.ScaleSetPriority) == aks.ScaleSetPrioritySpot {
		capacity = "spot"
	}
	for k, v := range pr.Tags {
		switch {
		case strings.EqualFold(k, protectedTag) && strings.EqualFold(val(v), "true"):
			g.Protected, g.ProtectedReason = true, "tagged "+protectedTag+"=true"
		case strings.EqualFold(k, limitsTag):
			g.LimitsManagedBy = val(v)
		case strings.EqualFold(k, managedByTag) && strings.EqualFold(val(v), "terraform"):
			g.TerraformManaged = true
		}
	}

	names := map[string]string{}
	pager := c.f.NewMachinesClient().NewListPager(c.group, c.name, name, nil)
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, nil, mapError(err)
		}
		for _, m := range page.Value {
			if m == nil || m.Properties == nil || val(m.Properties.ResourceID) == "" {
				continue
			}
			// The same ID as in the node's providerID, which differs in case.
			id, machine := strings.ToLower(val(m.Properties.ResourceID)), val(m.Name)
			machine = machine[strings.LastIndex(machine, "/")+1:]
			names[id] = machine
			g.Instances = append(g.Instances, entity.NodeGroupInstance{ID: id, InstanceType: val(pr.VMSize),
				Zone: strings.Join(strs(m.Zones), ","), NodeName: strings.ToLower(machine), CapacityType: capacity})
		}
	}
	g.Current = len(g.Instances)
	if stopped(ap) {
		g.Current = 0
	}
	if val(pr.Type) == aks.AgentPoolTypeVirtualMachines {
		g.Desired = g.Current
	}
	return g, names, nil
}

func stopped(ap *aks.AgentPool) bool {
	return ap.Properties.PowerState != nil && val(ap.Properties.PowerState.Code) == aks.CodeStopped
}

func val[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func strs(in []*string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		out = append(out, val(s))
	}
	return out
}

func mapError(err error) error {
	if err == nil {
		return nil
	}
	var auth *azidentity.AuthenticationFailedError
	if errors.As(err, &auth) {
		return fmt.Errorf("%w: Azure refused the sign-in: %v", port.ErrNotConfigured, err)
	}
	var re *azcore.ResponseError
	if !errors.As(err, &re) {
		return err
	}
	to := map[int]error{
		http.StatusBadRequest: port.ErrInvalid, http.StatusUnauthorized: port.ErrNotConfigured,
		http.StatusForbidden: port.ErrForbidden, http.StatusNotFound: port.ErrNodeGroupNotFound,
		http.StatusConflict: port.ErrConflict, http.StatusPreconditionFailed: port.ErrConflict,
	}[re.StatusCode]
	if to == nil {
		return err
	}
	// The SDK's own text is a page long: request, headers and body.
	return fmt.Errorf("%w: Azure answered %d %s", to, re.StatusCode, re.ErrorCode)
}
