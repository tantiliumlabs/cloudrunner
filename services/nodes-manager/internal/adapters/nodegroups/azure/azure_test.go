package azure

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	azfake "github.com/Azure/azure-sdk-for-go/sdk/azcore/fake"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	aks "github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/containerservice/armcontainerservice/v9"
	aksfake "github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/containerservice/armcontainerservice/v9/fake"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

const vmss = "/subscriptions/S1/resourceGroups/MC_shop/providers/Microsoft.Compute/virtualMachineScaleSets/"

// cloud is a small Azure, through the SDK's own fake server: two clusters
// of the same name, and the second one's pools.
type cloud struct {
	pools    map[string]*aks.AgentPool
	machines map[string][]string
	puts     []aks.AgentPool
	ifMatch  []string
	deleted  []string
	fail     int
	failCode string
}

func pool(name string, count int32, change func(*aks.ManagedClusterAgentPoolProfileProperties)) *aks.AgentPool {
	pr := &aks.ManagedClusterAgentPoolProfileProperties{
		Count: &count, VMSize: new("Standard_D4s_v5"), Type: new(aks.AgentPoolTypeVirtualMachineScaleSets),
		Mode: new(aks.AgentPoolModeUser), ProvisioningState: new("Succeeded"), ETag: new("e-" + name),
		NodeTaints: []*string{new("team=shop:NoSchedule")},
	}
	if change != nil {
		change(pr)
	}
	return &aks.AgentPool{Name: &name, Properties: pr}
}

func newCloud() *cloud {
	return &cloud{
		pools: map[string]*aks.AgentPool{
			"system": pool("system", 1, func(p *aks.ManagedClusterAgentPoolProfileProperties) { p.Mode = new(aks.AgentPoolModeSystem) }),
			"web": pool("web", 3, func(p *aks.ManagedClusterAgentPoolProfileProperties) {
				p.EnableAutoScaling, p.MinCount, p.MaxCount = new(true), new(int32(2)), new(int32(5))
				p.ScaleSetPriority = new(aks.ScaleSetPrioritySpot)
			}),
			"fixed": pool("fixed", 2, func(p *aks.ManagedClusterAgentPoolProfileProperties) {
				p.Tags = map[string]*string{"kubeopera-protected": new("true"), "managedby": new("Terraform")}
			}),
			"busy": pool("busy", 1, func(p *aks.ManagedClusterAgentPoolProfileProperties) { p.ProvisioningState = new("Upgrading") }),
			"off": pool("off", 2, func(p *aks.ManagedClusterAgentPoolProfileProperties) {
				p.PowerState = &aks.PowerState{Code: new(aks.CodeStopped)}
			}),
			"mixed": pool("mixed", 0, func(p *aks.ManagedClusterAgentPoolProfileProperties) {
				p.Type, p.Count = new(aks.AgentPoolTypeVirtualMachines), nil
			}),
		},
		machines: map[string][]string{"system": {"0"}, "web": {"0", "1", "7"}, "fixed": {"0", "1"}, "mixed": {"0"}, "off": {"0", "1"}},
	}
}

func provider(t *testing.T, c *cloud) *Provider {
	t.Helper()
	refused := func(e *azfake.ErrorResponder) bool {
		if c.fail != 0 {
			e.SetResponseError(c.fail, c.failCode)
		}
		return c.fail != 0
	}
	srv := &aksfake.ServerFactory{
		ManagedClustersServer: aksfake.ManagedClustersServer{
			NewListPager: func(*aks.ManagedClustersClientListOptions) (r azfake.PagerResponder[aks.ManagedClustersClientListResponse]) {
				if c.fail != 0 {
					r.AddResponseError(c.fail, c.failCode)
					return
				}
				for _, rg := range []string{"other", "shop"} {
					r.AddPage(http.StatusOK, aks.ManagedClustersClientListResponse{ManagedClusterListResult: aks.ManagedClusterListResult{Value: []*aks.ManagedCluster{{
						ID:   new("/subscriptions/S1/resourceGroups/" + rg + "/providers/Microsoft.ContainerService/managedClusters/prod"),
						Name: new("prod"), Location: new("westeurope"),
						Properties: &aks.ManagedClusterProperties{Fqdn: new(rg + "-dns-1.hcp.westeurope.azmk8s.io"), PrivateFQDN: new(rg + ".privatelink.westeurope.azmk8s.io")},
					}}}}, nil)
				}
				return
			},
		},
		AgentPoolsServer: aksfake.AgentPoolsServer{
			NewListPager: func(rg, _ string, _ *aks.AgentPoolsClientListOptions) (r azfake.PagerResponder[aks.AgentPoolsClientListResponse]) {
				if rg != "shop" {
					t.Errorf("read the other cluster's pools")
				}
				for _, p := range c.pools {
					r.AddPage(http.StatusOK, aks.AgentPoolsClientListResponse{AgentPoolListResult: aks.AgentPoolListResult{Value: []*aks.AgentPool{p}}}, nil)
				}
				return
			},
			Get: func(_ context.Context, _, _, name string, _ *aks.AgentPoolsClientGetOptions) (r azfake.Responder[aks.AgentPoolsClientGetResponse], e azfake.ErrorResponder) {
				if p := c.pools[name]; p != nil {
					r.SetResponse(http.StatusOK, aks.AgentPoolsClientGetResponse{AgentPool: *p}, nil)
				} else {
					e.SetResponseError(http.StatusNotFound, "NotFound")
				}
				return
			},
			BeginCreateOrUpdate: func(_ context.Context, _, _, _ string, p aks.AgentPool, o *aks.AgentPoolsClientBeginCreateOrUpdateOptions) (r azfake.PollerResponder[aks.AgentPoolsClientCreateOrUpdateResponse], e azfake.ErrorResponder) {
				c.puts = append(c.puts, p)
				c.ifMatch = append(c.ifMatch, val(o.IfMatch))
				r.SetTerminalResponse(http.StatusOK, aks.AgentPoolsClientCreateOrUpdateResponse{AgentPool: p}, nil)
				return
			},
			BeginDeleteMachines: func(_ context.Context, _, _, name string, m aks.AgentPoolDeleteMachinesParameter, _ *aks.AgentPoolsClientBeginDeleteMachinesOptions) (r azfake.PollerResponder[aks.AgentPoolsClientDeleteMachinesResponse], e azfake.ErrorResponder) {
				if !refused(&e) {
					c.deleted = append(c.deleted, name+":"+strings.Join(strs(m.MachineNames), ","))
					r.AddNonTerminalResponse(http.StatusAccepted, nil)
					r.SetTerminalResponse(http.StatusOK, aks.AgentPoolsClientDeleteMachinesResponse{}, nil)
				}
				return
			},
		},
		MachinesServer: aksfake.MachinesServer{
			NewListPager: func(_, _, name string, _ *aks.MachinesClientListOptions) (r azfake.PagerResponder[aks.MachinesClientListResponse]) {
				var v []*aks.Machine
				for _, n := range c.machines[name] {
					v = append(v, &aks.Machine{Name: new("aks-" + name + "-1-vmss00000" + n), Zones: []*string{new("1")},
						Properties: &aks.MachineProperties{ResourceID: new(vmss + "aks-" + name + "-1-vmss/virtualMachines/" + n)}})
				}
				r.AddPage(http.StatusOK, aks.MachinesClientListResponse{MachineListResult: aks.MachineListResult{Value: v}}, nil)
				return
			},
		},
	}
	p := New("S1")
	p.newFactory = func(sub string) (*aks.ClientFactory, error) {
		return aks.NewClientFactory(sub, &azfake.TokenCredential{}, &arm.ClientOptions{ClientOptions: policy.ClientOptions{
			Transport: aksfake.NewServerFactoryTransport(srv), Retry: policy.RetryOptions{MaxRetries: -1}}})
	}
	return p
}

var prod = port.ClusterScope{ClusterID: "c1", ClusterName: "our shop", Provider: "azure", APIServer: "https://shop-dns-1.hcp.westeurope.azmk8s.io:443"}

// id is an instance as the node's providerID gives it, lower-cased.
func id(poolName, n string) string {
	return strings.ToLower(vmss + "aks-" + poolName + "-1-vmss/virtualMachines/" + n)
}

func TestListsTheClustersPools(t *testing.T) {
	got, err := provider(t, newCloud()).List(t.Context(), prod)
	if err != nil || len(got) != 6 {
		t.Fatalf("%+v, %v", got, err)
	}
	by := map[string]entity.NodeGroup{}
	for _, g := range got {
		by[g.ID] = g
	}
	if w := by["web"]; w.Min != 2 || w.Max != 5 || w.Desired != 3 || w.Current != 3 || !w.AutoscalerManaged || w.NoLimits || w.Region != "westeurope" {
		t.Errorf("web = %+v", w)
	}
	if i := by["web"].Instances[2]; i.ID != id("web", "7") || i.NodeName != "aks-web-1-vmss000007" || i.CapacityType != "spot" {
		t.Errorf("instance = %+v", i)
	}
	if f := by["fixed"]; !f.Protected || !f.TerraformManaged || !f.NoLimits || f.Min != 0 {
		t.Errorf("fixed = %+v", f)
	}
	if by["system"].Min != 1 || by["off"].Current != 0 || by["mixed"].Desired != 1 {
		t.Errorf("system %+v, off %+v, mixed %+v", by["system"], by["off"], by["mixed"])
	}
}

func TestFindsTheClusterByItsAPIServer(t *testing.T) {
	p := provider(t, newCloud())
	for name, c := range map[string]struct {
		scope port.ClusterScope
		want  error
	}{
		"public address":         {prod, nil},
		"private address":        {port.ClusterScope{APIServer: "https://SHOP.privatelink.westeurope.azmk8s.io"}, nil},
		"same name, other place": {port.ClusterScope{ClusterName: "prod", APIServer: "https://1.1.1.1"}, port.ErrNotSupported},
		"other region":           {port.ClusterScope{ClusterName: "prod", Region: "eastus"}, port.ErrNotSupported},
		"nothing known":          {port.ClusterScope{}, port.ErrNotSupported},
	} {
		if _, err := p.Get(t.Context(), c.scope, "web"); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	if _, err := New("").List(t.Context(), prod); !errors.Is(err, port.ErrNotConfigured) {
		t.Errorf("no subscription: %v", err)
	}
	t.Setenv("AZURE_FEDERATED_TOKEN_FILE", "")
	t.Setenv("AZURE_TENANT_ID", "")
	t.Setenv("AZURE_CLIENT_ID", "")
	if _, err := New("S1").List(t.Context(), prod); !errors.Is(err, port.ErrNotConfigured) {
		t.Errorf("no credentials: %v", err)
	}
}

func TestSetSize(t *testing.T) {
	for name, c := range map[string]struct {
		pool   string
		change entity.SizeChange
		count  int32
		want   error
	}{
		"desired":                   {"system", entity.SizeChange{Desired: new(4)}, 4, nil},
		"max below the size":        {"web", entity.SizeChange{Max: new(2)}, 2, nil},
		"min above the size":        {"web", entity.SizeChange{Min: new(4)}, 4, nil},
		"limits without autoscaler": {"system", entity.SizeChange{Max: new(9)}, 0, port.ErrInvalid},
		"during an upgrade":         {"busy", entity.SizeChange{Desired: new(2)}, 0, port.ErrConflict},
		"stopped":                   {"off", entity.SizeChange{Desired: new(3)}, 0, port.ErrConflict},
		"mixed sizes":               {"mixed", entity.SizeChange{Desired: new(3)}, 0, port.ErrNotSupported},
		"no such pool":              {"nope", entity.SizeChange{Desired: new(3)}, 0, port.ErrNodeGroupNotFound},
	} {
		cl := newCloud()
		err := provider(t, cl).SetSize(t.Context(), prod, c.pool, c.change)
		if !errors.Is(err, c.want) || (len(cl.puts) == 1) != (c.want == nil) {
			t.Errorf("%s: %v, %d puts", name, err, len(cl.puts))
			continue
		}
		if c.want != nil {
			continue
		}
		pr := cl.puts[0].Properties
		if val(pr.Count) != c.count || cl.ifMatch[0] != "e-"+c.pool {
			t.Errorf("%s: count %d, if-match %q", name, val(pr.Count), cl.ifMatch[0])
		}
		// What wasn't changed goes back as it was.
		if val(pr.VMSize) != "Standard_D4s_v5" || len(pr.NodeTaints) != 1 || val(pr.Mode) == "" {
			t.Errorf("%s: lost settings: %+v", name, pr)
		}
	}
}

func TestRemoveDeletesExactlyThatMachine(t *testing.T) {
	c := newCloud()
	p := provider(t, c)
	if err := p.RemoveInstance(t.Context(), prod, "web", id("web", "7")); err != nil {
		t.Fatal(err)
	}
	if len(c.deleted) != 1 || c.deleted[0] != "web:aks-web-1-vmss000007" {
		t.Errorf("deleted %v", c.deleted)
	}
	if err := p.RemoveInstance(t.Context(), prod, "web", id("fixed", "0")); !errors.Is(err, port.ErrInvalid) || len(c.deleted) != 1 {
		t.Errorf("another pool's machine: %v, deleted %v", err, c.deleted)
	}
}

func TestErrors(t *testing.T) {
	for code, want := range map[int]error{
		400: port.ErrInvalid, 401: port.ErrNotConfigured, 403: port.ErrForbidden, 409: port.ErrConflict, 412: port.ErrConflict, 503: nil,
	} {
		c := newCloud()
		c.fail, c.failCode = code, "SomeCode"
		_, err := provider(t, c).List(t.Context(), prod)
		var re *azcore.ResponseError
		if err == nil || (want != nil && (!errors.Is(err, want) || !strings.Contains(err.Error(), "SomeCode"))) || (want == nil && !errors.As(err, &re)) {
			t.Errorf("%d: %v, want %v", code, err, want)
		}
	}
}
