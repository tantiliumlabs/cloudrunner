// Package karpenter manages Karpenter on one cluster through its
// provider-neutral API (karpenter.sh/v1 NodePools and NodeClaims) plus
// whatever provider NodeClass CRDs the cluster serves (EC2NodeClass on AWS,
// AKSNodeClass on Azure, ...), discovered at runtime -- nothing here is tied
// to one cloud.
package karpenter

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

const (
	coreGroup   = "karpenter.sh"
	coreVersion = "v1"
	// EKS Auto Mode is Karpenter run by AWS: the same NodePools, but its
	// NodeClass is in this group.
	eksAutoModeGroup = "eks.amazonaws.com"
	fieldManager     = "kubeopera-nodes-manager"
	// How long a discovery result is trusted before asking the API server
	// again (CRDs get installed/removed rarely).
	discoveryTTL = 2 * time.Minute
)

var (
	nodePoolGVR  = schema.GroupVersionResource{Group: coreGroup, Version: coreVersion, Resource: "nodepools"}
	nodeClaimGVR = schema.GroupVersionResource{Group: coreGroup, Version: coreVersion, Resource: "nodeclaims"}

	// ErrNotInstalled: the cluster doesn't serve karpenter.sh/v1.
	ErrNotInstalled = errors.New("karpenter is not installed on this cluster")
	// ErrNotFound: the named object doesn't exist.
	ErrNotFound = errors.New("not found")
	// ErrAlreadyExists: create of an object that already exists.
	ErrAlreadyExists = errors.New("already exists")
	// ErrUnknownNodeClassKind: a NodeClass kind the cluster doesn't serve.
	ErrUnknownNodeClassKind = errors.New("node class kind not served by this cluster")
)

// Client talks to Karpenter on one cluster.
type Client struct {
	dyn  dynamic.Interface
	disc discovery.DiscoveryInterface

	mu       sync.Mutex
	status   *entity.KarpenterStatus
	statusAt time.Time
}

// NewClientFrom builds a Client from existing dynamic and discovery
// clients (tests, or callers that already hold them).
func NewClientFrom(dyn dynamic.Interface, disc discovery.DiscoveryInterface) *Client {
	return &Client{dyn: dyn, disc: disc}
}

// NewClient builds a Client for the cluster behind cfg.
func NewClient(cfg *rest.Config) (*Client, error) {
	cfg = rest.CopyConfig(cfg)
	if cfg.Timeout == 0 {
		cfg.Timeout = 20 * time.Second
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("dynamic client: %w", err)
	}
	disc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("discovery client: %w", err)
	}
	return &Client{dyn: dyn, disc: disc}, nil
}

// Status reports whether Karpenter is installed and which NodeClass kinds
// the cluster serves. Cached for discoveryTTL; refresh forces a new lookup.
func (c *Client) Status(_ context.Context, refresh bool) entity.KarpenterStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !refresh && c.status != nil && time.Since(c.statusAt) < discoveryTTL {
		return *c.status
	}
	st := c.discover()
	c.status, c.statusAt = &st, time.Now()
	return st
}

func (c *Client) discover() entity.KarpenterStatus {
	st := entity.KarpenterStatus{NodeClassKinds: []entity.NodeClassKind{}}
	groups, err := c.disc.ServerGroups()
	if err != nil {
		st.Error = fmt.Sprintf("discovery failed: %v", err)
		return st
	}
	for _, g := range groups.Groups {
		if !strings.Contains(g.Name, "karpenter") && g.Name != eksAutoModeGroup {
			continue
		}
		if g.Name == coreGroup {
			for _, v := range g.Versions {
				if v.Version == coreVersion {
					st.Installed = true
				}
			}
			continue
		}
		gv := g.PreferredVersion.GroupVersion
		list, err := c.disc.ServerResourcesForGroupVersion(gv)
		if err != nil {
			continue
		}
		for _, r := range list.APIResources {
			if strings.Contains(r.Name, "/") || !strings.HasSuffix(r.Kind, "NodeClass") {
				continue
			}
			st.NodeClassKinds = append(st.NodeClassKinds, entity.NodeClassKind{
				Group: g.Name, Version: g.PreferredVersion.Version, Kind: r.Kind, Resource: r.Name,
			})
		}
	}
	sort.Slice(st.NodeClassKinds, func(i, j int) bool { return st.NodeClassKinds[i].Kind < st.NodeClassKinds[j].Kind })
	st.Provider = guessProvider(st.NodeClassKinds)
	return st
}

func guessProvider(kinds []entity.NodeClassKind) string {
	for _, k := range kinds {
		switch {
		case strings.HasSuffix(k.Group, ".aws"), k.Group == eksAutoModeGroup:
			return "aws"
		case strings.Contains(k.Group, "azure"):
			return "azure"
		case strings.Contains(k.Group, "gcp"), strings.Contains(k.Group, "google"):
			return "gcp"
		}
	}
	return ""
}

func (c *Client) requireInstalled(ctx context.Context) error {
	if c.Status(ctx, false).Installed {
		return nil
	}
	// A cached "not installed" may be stale right after an install.
	if c.Status(ctx, true).Installed {
		return nil
	}
	return ErrNotInstalled
}

func (c *Client) nodeClassGVR(ctx context.Context, kind string) (schema.GroupVersionResource, entity.NodeClassKind, error) {
	for _, refresh := range []bool{false, true} {
		for _, k := range c.Status(ctx, refresh).NodeClassKinds {
			if strings.EqualFold(k.Kind, kind) {
				return schema.GroupVersionResource{Group: k.Group, Version: k.Version, Resource: k.Resource}, k, nil
			}
		}
	}
	return schema.GroupVersionResource{}, entity.NodeClassKind{}, fmt.Errorf("%w: %s", ErrUnknownNodeClassKind, kind)
}

// mapErr turns API errors into this package's sentinel errors.
func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case apierrors.IsNotFound(err):
		return ErrNotFound
	case apierrors.IsAlreadyExists(err):
		return ErrAlreadyExists
	case meta.IsNoMatchError(err):
		return ErrNotInstalled
	}
	return err
}

// managedBy names an owner whose next sync would revert edits made through
// this API (Flux, Argo CD, Helm), or "".
func managedBy(obj *unstructured.Unstructured) string {
	l, a := obj.GetLabels(), obj.GetAnnotations()
	switch {
	case l["kustomize.toolkit.fluxcd.io/name"] != "", l["helm.toolkit.fluxcd.io/name"] != "":
		return "flux"
	case a["argocd.argoproj.io/tracking-id"] != "", l["argocd.argoproj.io/instance"] != "":
		return "argocd"
	case l["app.kubernetes.io/managed-by"] == "Helm":
		return "helm"
	}
	return ""
}

func conditions(obj *unstructured.Unstructured) []entity.Condition {
	raw, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	out := make([]entity.Condition, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		out = append(out, entity.Condition{
			Type: str(m["type"]), Status: str(m["status"]), Reason: str(m["reason"]), Message: str(m["message"]),
		})
	}
	return out
}

func conditionTrue(conds []entity.Condition, typ string) bool {
	for _, c := range conds {
		if c.Type == typ {
			return c.Status == "True"
		}
	}
	return false
}

func str(v interface{}) string {
	switch t := v.(type) {
	case string:
		return t
	case nil:
		return ""
	default:
		return fmt.Sprint(t)
	}
}

func stringMap(v interface{}) map[string]string {
	m, ok := v.(map[string]interface{})
	if !ok || len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, val := range m {
		out[k] = str(val)
	}
	return out
}

func timePtr(obj *unstructured.Unstructured) *time.Time {
	t := obj.GetCreationTimestamp().Time
	if t.IsZero() {
		return nil
	}
	return &t
}
