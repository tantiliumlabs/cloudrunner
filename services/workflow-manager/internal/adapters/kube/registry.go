// Package kube holds the Kubernetes-side adapters: which clusters to watch
// (Registry) and the host's data-pipeline plane (DataPlane).
package kube

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/adapters/argo"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

// LoadConfig is in-cluster config, falling back to the local kubeconfig
// for development (same as build-service).
func LoadConfig() (*rest.Config, error) {
	if cfg, err := rest.InClusterConfig(); err == nil {
		return cfg, nil
	}
	path := os.Getenv("KUBECONFIG")
	if path == "" {
		home, _ := os.UserHomeDir()
		path = filepath.Join(home, ".kube", "config")
	}
	return clientcmd.BuildConfigFromFlags("", path)
}

// HostInfo optionally overrides how the host is described before it's
// registered. Empty fields are discovered (see inspectHost).
type HostInfo struct {
	ID, Name, Provider, Region string
}

// inspectHost identifies the cluster this service runs in exactly the way
// kubeopera-api's "Register this cluster" does (SelfInspector): the
// kube-system namespace UID as a stable fingerprint, provider and region
// from the nodes' AWS ProviderIDs. That's what lets the registry recognise
// the host's registry row as soon as someone registers it in the UI.
func inspectHost(ctx context.Context, core kubernetes.Interface) (uid, provider, region string, err error) {
	ns, err := core.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil {
		return "", "", "", err
	}
	uid = string(ns.UID)
	nodes, err := core.CoreV1().Nodes().List(ctx, metav1.ListOptions{Limit: 20})
	if err == nil {
		for _, n := range nodes.Items {
			rest, ok := strings.CutPrefix(n.Spec.ProviderID, "aws://")
			if !ok {
				continue
			}
			parts := strings.Split(strings.TrimPrefix(rest, "/"), "/")
			if len(parts) > 0 && parts[0] != "" {
				return uid, "aws", strings.TrimRight(parts[0], "abcdefghijklmnopqrstuvwxyz"), nil
			}
		}
	}
	return uid, "", "", nil
}

// Registry implements ports.ClusterRegistry from kubeopera-api's cluster
// registry. The host is always present; other clusters are added when they
// have a kubeconfig Secret this service can read.
type Registry struct {
	source        ports.ClusterSource // nil: host only
	hostCfg       *rest.Config
	hostCore      kubernetes.Interface
	hostFallback  HostInfo
	hostServerURL string
	secretNS      string
	log           *slog.Logger

	mu       sync.RWMutex
	hostUID  string
	hostID   string
	clusters map[string]*argo.Cluster
	prints   map[string]string
}

func NewRegistry(source ports.ClusterSource, hostCfg *rest.Config, host HostInfo, hostServerURL, secretNS string, log *slog.Logger) (*Registry, error) {
	core, err := kubernetes.NewForConfig(hostCfg)
	if err != nil {
		return nil, err
	}
	return &Registry{source: source, hostCfg: hostCfg, hostCore: core, hostFallback: host, hostServerURL: hostServerURL,
		secretNS: secretNS, log: log, clusters: map[string]*argo.Cluster{}, prints: map[string]string{}}, nil
}

func (r *Registry) Refresh(ctx context.Context) error {
	var registered []domain.RegisteredCluster
	var srcErr error
	if r.source != nil {
		registered, srcErr = r.source.ListClusters(ctx)
	}

	next := map[string]*argo.Cluster{}
	prints := map[string]string{}
	r.mu.RLock()
	current, currentPrints := r.clusters, r.prints
	r.mu.RUnlock()
	if srcErr != nil {
		// Keep watching what we have; just make sure the host is there.
		if len(current) > 0 {
			return srcErr
		}
	}

	hostInfo := r.unregisteredHost(ctx)
	// The registered host is the row whose fingerprint is ours; failing a
	// fingerprint (older rows), the row marked is_host.
	var byUID, byFlag *domain.RegisteredCluster
	for i := range registered {
		c := &registered[i]
		if r.hostUID != "" && c.ClusterUID == r.hostUID {
			byUID = c
		} else if c.IsHost {
			byFlag = c
		}
	}
	host := byUID
	if host == nil {
		host = byFlag
	}
	if host != nil {
		hostInfo = ports.ClusterInfo{ID: host.ID, Name: host.Name, Provider: host.Provider, Region: host.Region, IsHost: true}
	}
	add := func(info ports.ClusterInfo, cfg *rest.Config, serverURL, fingerprint string) {
		if old, ok := current[info.ID]; ok && currentPrints[info.ID] == fingerprint {
			next[info.ID], prints[info.ID] = old, fingerprint
			return
		}
		cl, err := argo.NewCluster(info, cfg, serverURL)
		if err != nil {
			r.log.Warn("building cluster client failed", "cluster", info.ID, "error", err)
			return
		}
		next[info.ID], prints[info.ID] = cl, fingerprint
	}
	add(hostInfo, r.hostCfg, r.hostServerURL, "host|"+hostInfo.ID+"|"+hostInfo.Provider+"|"+hostInfo.Region+"|"+hostInfo.Name)

	for _, c := range registered {
		if c.ID == hostInfo.ID || c.IsHost || c.KubeconfigSecret == "" {
			continue
		}
		raw, err := r.readKubeconfig(ctx, c.KubeconfigSecret)
		if err != nil {
			r.log.Warn("reading cluster kubeconfig failed; not watching it", "cluster", c.ID, "error", err)
			continue
		}
		cfg, err := clientcmd.RESTConfigFromKubeConfig(raw)
		if err != nil {
			r.log.Warn("parsing cluster kubeconfig failed; not watching it", "cluster", c.ID, "error", err)
			continue
		}
		cfg.Timeout = 0 // watches are long-lived
		sum := sha256.Sum256(raw)
		info := ports.ClusterInfo{ID: c.ID, Name: c.Name, Provider: c.Provider, Region: c.Region}
		add(info, cfg, "", hex.EncodeToString(sum[:])+"|"+c.Name+"|"+c.Provider+"|"+c.Region)
	}

	r.mu.Lock()
	r.clusters, r.prints, r.hostID = next, prints, hostInfo.ID
	r.mu.Unlock()
	return srcErr
}

// unregisteredHost is how the host is described until it's registered:
// "host-<fingerprint>" (stable across restarts), with discovered provider
// and region unless HostInfo overrides them.
func (r *Registry) unregisteredHost(ctx context.Context) ports.ClusterInfo {
	if r.hostUID == "" {
		uid, provider, region, err := inspectHost(ctx, r.hostCore)
		if err != nil {
			r.log.Warn("inspecting the host cluster failed", "error", err)
		} else {
			r.hostUID = uid
			if r.hostFallback.Provider == "" {
				r.hostFallback.Provider = provider
			}
			if r.hostFallback.Region == "" {
				r.hostFallback.Region = region
			}
		}
	}
	info := ports.ClusterInfo{ID: r.hostFallback.ID, Name: r.hostFallback.Name, Provider: r.hostFallback.Provider, Region: r.hostFallback.Region, IsHost: true}
	if info.ID == "" {
		info.ID = "host"
		if len(r.hostUID) >= 8 {
			info.ID = "host-" + r.hostUID[:8]
		}
	}
	if info.Name == "" {
		info.Name = "Host Cluster"
	}
	return info
}

// readKubeconfig reads a registered cluster's kubeconfig Secret (written by
// kubeopera-api / host-cluster-controller in kubeopera-system).
func (r *Registry) readKubeconfig(ctx context.Context, name string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	sec, err := r.hostCore.CoreV1().Secrets(r.secretNS).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	for _, k := range []string{"kubeconfig", "value", "config"} {
		if v := sec.Data[k]; len(v) > 0 {
			return v, nil
		}
	}
	return nil, fmt.Errorf("secret %s/%s has no kubeconfig key", r.secretNS, name)
}

func (r *Registry) Get(id string) (ports.ArgoCluster, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	c, ok := r.clusters[id]
	if !ok {
		return nil, false
	}
	return c, true
}

func (r *Registry) List() []ports.ArgoCluster {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := make([]string, 0, len(r.clusters))
	for id := range r.clusters {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]ports.ArgoCluster, 0, len(ids))
	for _, id := range ids {
		out = append(out, r.clusters[id])
	}
	return out
}

func (r *Registry) HostID() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.hostID
}
