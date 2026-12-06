// Package argo implements ports.ArgoCluster on Argo Workflows, without the
// Argo Go SDK (the same approach as build-service): Workflows are plain
// custom resources through the dynamic client, and the one operation with
// no CRD-level equivalent -- retrying a finished Workflow in place -- goes
// through argo-server's REST API.
package argo

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

var WorkflowGVR = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "workflows"}

const (
	labelWorkflow   = "workflows.argoproj.io/workflow"
	labelInstanceID = "workflows.argoproj.io/controller-instanceid"
	annotationNode  = "workflows.argoproj.io/node-id"

	// LabelDataNamespace marks tenant data namespaces on the host; their
	// kubeopera.io/tenant-id label is what attributes runs to a tenant.
	LabelDataNamespace = "kubeopera.io/data-namespace"
)

// Cluster is one watched cluster.
type Cluster struct {
	info ports.ClusterInfo
	cfg  *rest.Config
	dyn  dynamic.Interface
	core kubernetes.Interface
	http *http.Client

	// serverURL is a directly reachable argo-server (the host's data
	// controller). Without it, argo-server is reached through the
	// Kubernetes API's service proxy at the discovered serverRef.
	serverURL string
	serverRef string
}

func NewCluster(info ports.ClusterInfo, cfg *rest.Config, serverURL string) (*Cluster, error) {
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("dynamic client: %w", err)
	}
	core, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("clientset: %w", err)
	}
	return &Cluster{info: info, cfg: cfg, dyn: dyn, core: core, serverURL: strings.TrimRight(serverURL, "/"),
		http: &http.Client{Timeout: 20 * time.Second}}, nil
}

func (c *Cluster) Info() ports.ClusterInfo { return c.info }

// Discover checks for the Workflow CRD and locates argo-server.
func (c *Cluster) Discover(ctx context.Context) (domain.ArgoDiscovery, error) {
	res, err := c.core.Discovery().ServerResourcesForGroupVersion(WorkflowGVR.GroupVersion().String())
	if err != nil {
		if apierrors.IsNotFound(err) {
			return domain.ArgoDiscovery{}, nil
		}
		return domain.ArgoDiscovery{}, fmt.Errorf("probing for Argo: %w", err)
	}
	found := false
	for _, r := range res.APIResources {
		if r.Name == WorkflowGVR.Resource {
			found = true
		}
	}
	if !found {
		return domain.ArgoDiscovery{}, nil
	}
	d := domain.ArgoDiscovery{Detected: true}
	if c.serverURL != "" {
		d.ServerRef = c.serverURL
		return d, nil
	}
	svcs, err := c.core.CoreV1().Services("").List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/component=server"})
	if err == nil {
		d.ServerRef = pickArgoServer(svcs.Items)
	}
	if d.ServerRef == "" {
		// Upstream's plain manifests: Service argo-server, no chart labels.
		if svc, err := c.core.CoreV1().Services("argo").Get(ctx, "argo-server", metav1.GetOptions{}); err == nil {
			d.ServerRef = pickArgoServer([]corev1.Service{*svc})
		}
	}
	c.serverRef = d.ServerRef
	return d, nil
}

func pickArgoServer(svcs []corev1.Service) string {
	sort.Slice(svcs, func(i, j int) bool { return svcs[i].Namespace+svcs[i].Name < svcs[j].Namespace+svcs[j].Name })
	for _, s := range svcs {
		if !strings.Contains(s.Name, "argo") {
			continue
		}
		for _, p := range s.Spec.Ports {
			if p.Port == 2746 || p.Name == "web" || p.Name == "http" || p.Name == "https" {
				return fmt.Sprintf("%s/%s:%d", s.Namespace, s.Name, p.Port)
			}
		}
	}
	return ""
}

// Watch runs a Workflow informer over all namespaces until ctx is done. On
// the host it first syncs a namespace informer for tenant attribution.
func (c *Cluster) Watch(ctx context.Context, h ports.WatchHandler) error {
	tenantOf := func(string) string { return "" }
	if c.info.IsHost {
		nsFactory := informers.NewSharedInformerFactoryWithOptions(c.core, 10*time.Minute,
			informers.WithTweakListOptions(func(o *metav1.ListOptions) { o.LabelSelector = LabelDataNamespace + "=true" }))
		nsInformer := nsFactory.Core().V1().Namespaces()
		lister := nsInformer.Lister()
		nsInformer.Informer()
		nsFactory.Start(ctx.Done())
		defer nsFactory.Shutdown()
		if !cache.WaitForCacheSync(ctx.Done(), nsInformer.Informer().HasSynced) {
			return ctx.Err()
		}
		tenantOf = func(ns string) string {
			n, err := lister.Get(ns)
			if err != nil {
				return ""
			}
			return n.Labels[labelTenantID]
		}
	}

	factory := dynamicinformer.NewDynamicSharedInformerFactory(c.dyn, 10*time.Minute)
	informer := factory.ForResource(WorkflowGVR).Informer()
	watchErr := make(chan error, 1)
	_ = informer.SetWatchErrorHandler(func(_ *cache.Reflector, err error) {
		if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) {
			select {
			case watchErr <- err:
			default:
			}
		}
	})
	onChange := func(obj interface{}) {
		if u, ok := obj.(*unstructured.Unstructured); ok {
			h.Upsert(Normalize(u, c.info, tenantOf))
		}
	}
	if _, err := informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    onChange,
		UpdateFunc: func(_, obj interface{}) { onChange(obj) },
		DeleteFunc: func(obj interface{}) {
			if t, ok := obj.(cache.DeletedFinalStateUnknown); ok {
				obj = t.Obj
			}
			if u, ok := obj.(*unstructured.Unstructured); ok {
				h.Delete(u.GetNamespace(), u.GetName(), string(u.GetUID()))
			}
		},
	}); err != nil {
		return err
	}
	factory.Start(ctx.Done())
	defer factory.Shutdown()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-watchErr:
		return fmt.Errorf("no access to workflows: %w", err)
	}
}

func (c *Cluster) workflows(ns string) dynamic.ResourceInterface {
	return c.dyn.Resource(WorkflowGVR).Namespace(ns)
}

// Shutdown sets spec.shutdown, Argo's own CRD-level stop/terminate switch.
func (c *Cluster) Shutdown(ctx context.Context, namespace, name, strategy string) error {
	patch := []byte(fmt.Sprintf(`{"spec":{"shutdown":%q}}`, strategy))
	_, err := c.workflows(namespace).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})
	return mapKubeErr(err)
}

// Retry asks argo-server to retry the Workflow's failed nodes in place.
func (c *Cluster) Retry(ctx context.Context, namespace, name string) error {
	body, _ := json.Marshal(map[string]string{"name": name, "namespace": namespace})
	_, err := c.argoServer(ctx, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%s/%s/retry", namespace, name), body)
	return err
}

// CompleteSuspendedNode is `argo node set`: argo-server updates the
// running suspend node matched by template name -- its phase, message and
// (supplied) output parameters -- and the controller carries on from it.
func (c *Cluster) CompleteSuspendedNode(ctx context.Context, namespace, workflow, templateName string, succeeded bool, message string, outputs map[string]string) error {
	phase := "Succeeded"
	if !succeeded {
		phase = "Failed"
	}
	body := map[string]string{
		"name": workflow, "namespace": namespace,
		"nodeFieldSelector": "templateName=" + templateName,
		"phase":             phase,
		"message":           message,
	}
	if len(outputs) > 0 {
		raw, _ := json.Marshal(outputs)
		body["outputParameters"] = string(raw)
	}
	b, _ := json.Marshal(body)
	_, err := c.argoServer(ctx, http.MethodPut, fmt.Sprintf("/api/v1/workflows/%s/%s/set", namespace, workflow), b)
	return err
}

func (c *Cluster) Resubmit(ctx context.Context, namespace, name, templateRef string, params, labels map[string]string) (string, error) {
	live, err := c.workflows(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if templateRef == "" {
			return "", fmt.Errorf("%w: the workflow is gone and wasn't started from a template, so it can't be resubmitted", domain.ErrConflict)
		}
		return c.SubmitFromTemplate(ctx, namespace, templateRef, params, labels)
	}
	if err != nil {
		return "", mapKubeErr(err)
	}
	spec, _, _ := unstructured.NestedMap(live.Object, "spec")
	delete(spec, "shutdown")
	newLabels := map[string]interface{}{}
	for k, v := range live.GetLabels() {
		if !strings.HasPrefix(k, "workflows.argoproj.io/") || k == labelInstanceID {
			newLabels[k] = v
		}
	}
	for k, v := range labels {
		newLabels[k] = v
	}
	wf := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Workflow",
		"metadata": map[string]interface{}{
			"generateName": generateName(name),
			"namespace":    namespace,
			"labels":       newLabels,
		},
		"spec": spec,
	}}
	created, err := c.workflows(namespace).Create(ctx, wf, metav1.CreateOptions{})
	if err != nil {
		return "", mapKubeErr(err)
	}
	return created.GetName(), nil
}

func (c *Cluster) SubmitFromTemplate(ctx context.Context, namespace, template string, params, labels map[string]string) (string, error) {
	spec := map[string]interface{}{"workflowTemplateRef": map[string]interface{}{"name": template}}
	if len(params) > 0 {
		names := make([]string, 0, len(params))
		for k := range params {
			names = append(names, k)
		}
		sort.Strings(names)
		list := make([]interface{}, 0, len(names))
		for _, k := range names {
			list = append(list, map[string]interface{}{"name": k, "value": params[k]})
		}
		spec["arguments"] = map[string]interface{}{"parameters": list}
	}
	l := map[string]interface{}{}
	for k, v := range labels {
		l[k] = v
	}
	wf := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Workflow",
		"metadata":   map[string]interface{}{"generateName": generateName(template), "namespace": namespace, "labels": l},
		"spec":       spec,
	}}
	created, err := c.workflows(namespace).Create(ctx, wf, metav1.CreateOptions{})
	if err != nil {
		return "", mapKubeErr(err)
	}
	return created.GetName(), nil
}

func generateName(base string) string {
	if len(base) > 50 {
		base = strings.TrimRight(base[:50], "-.")
	}
	return base + "-"
}

// findPod finds a node's pod by Argo's node-id annotation.
func (c *Cluster) findPod(ctx context.Context, namespace, workflow, nodeID string) (*corev1.Pod, error) {
	pods, err := c.core.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: labelWorkflow + "=" + workflow})
	if err != nil {
		return nil, mapKubeErr(err)
	}
	for i := range pods.Items {
		if pods.Items[i].Annotations[annotationNode] == nodeID {
			return &pods.Items[i], nil
		}
	}
	return nil, fmt.Errorf("%w: the step's pod no longer exists", domain.ErrNotFound)
}

func userContainers(pod *corev1.Pod) []string {
	var out []string
	for _, ct := range pod.Spec.InitContainers {
		if ct.Name != "init" {
			out = append(out, ct.Name)
		}
	}
	return append(out, "main")
}

func (c *Cluster) NodeLogs(ctx context.Context, namespace, workflow, nodeID string, tail int) (string, error) {
	pod, err := c.findPod(ctx, namespace, workflow, nodeID)
	if err != nil {
		return "", err
	}
	containers := userContainers(pod)
	var buf strings.Builder
	read := 0
	for _, ct := range containers {
		opts := &corev1.PodLogOptions{Container: ct}
		if tail > 0 {
			t := int64(tail)
			opts.TailLines = &t
		}
		stream, err := c.core.CoreV1().Pods(namespace).GetLogs(pod.Name, opts).Stream(ctx)
		if err != nil {
			continue // container never started
		}
		data, _ := io.ReadAll(io.LimitReader(stream, 1<<20))
		stream.Close()
		read++
		if len(bytes.TrimSpace(data)) == 0 {
			continue
		}
		if len(containers) > 1 {
			fmt.Fprintf(&buf, "── %s ──\n", ct)
		}
		buf.Write(data)
		if !bytes.HasSuffix(data, []byte("\n")) {
			buf.WriteByte('\n')
		}
	}
	if read == 0 {
		return "", fmt.Errorf("%w: no logs yet", domain.ErrNotFound)
	}
	return buf.String(), nil
}

// FollowNodeLogs streams the main container's log, starting with its last
// 200 lines, until it exits or ctx is done.
func (c *Cluster) FollowNodeLogs(ctx context.Context, namespace, workflow, nodeID string, emit func(string) error) error {
	pod, err := c.findPod(ctx, namespace, workflow, nodeID)
	if err != nil {
		return err
	}
	tail := int64(200)
	stream, err := c.core.CoreV1().Pods(namespace).GetLogs(pod.Name, &corev1.PodLogOptions{Container: "main", Follow: true, TailLines: &tail}).Stream(ctx)
	if err != nil {
		return mapKubeErr(err)
	}
	defer stream.Close()
	sc := bufio.NewScanner(stream)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		if err := emit(sc.Text()); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}

// argoServer calls argo-server, directly when serverURL is set, otherwise
// through the API server's service proxy. Unreachable, unauthorized or
// unknown-route answers become ErrUnavailable (callers fall back);
// argo-server refusing the operation itself becomes ErrConflict.
func (c *Cluster) argoServer(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	if c.serverURL != "" {
		return c.argoServerDirect(ctx, method, path, body)
	}
	if c.serverRef == "" {
		return nil, fmt.Errorf("%w: no argo-server found on cluster %s", domain.ErrUnavailable, c.info.ID)
	}
	ns, svcPort, _ := strings.Cut(c.serverRef, "/")
	var lastErr error
	for _, scheme := range []string{"", "https:"} {
		raw, err := c.core.CoreV1().RESTClient().Verb(method).
			AbsPath("/api/v1/namespaces/"+ns+"/services/"+scheme+svcPort+"/proxy"+path).
			SetHeader("Content-Type", "application/json").Body(body).Do(ctx).Raw()
		if err == nil {
			return raw, nil
		}
		lastErr = err
		var se *apierrors.StatusError
		if errors.As(err, &se) {
			if code := int(se.ErrStatus.Code); code == http.StatusBadRequest || code == http.StatusConflict || code == http.StatusPreconditionFailed {
				return nil, fmt.Errorf("%w: %s", domain.ErrConflict, argoMessage(raw, se.ErrStatus.Message))
			}
		}
	}
	return nil, fmt.Errorf("%w: argo-server via service proxy: %v", domain.ErrUnavailable, lastErr)
}

func (c *Cluster) argoServerDirect(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	return CallArgoServer(ctx, c.http, c.cfg, c.serverURL, method, path, body)
}

// CallArgoServer calls an argo-server running in client auth mode with
// this service's own (rotated, re-read each call) ServiceAccount token.
func CallArgoServer(ctx context.Context, hc *http.Client, cfg *rest.Config, serverURL, method, path string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, serverURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	token, err := bearerToken(cfg)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", domain.ErrUnavailable, err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: argo-server unreachable: %v", domain.ErrUnavailable, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode < 300:
		return raw, nil
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusConflict ||
		resp.StatusCode == http.StatusPreconditionFailed || resp.StatusCode == http.StatusUnprocessableEntity:
		return nil, fmt.Errorf("%w: %s", domain.ErrConflict, argoMessage(raw, resp.Status))
	default:
		return nil, fmt.Errorf("%w: argo-server returned %d: %s", domain.ErrUnavailable, resp.StatusCode, argoMessage(raw, resp.Status))
	}
}

// argoMessage pulls the message out of a gRPC-gateway error body.
func argoMessage(raw []byte, fallback string) string {
	var e struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &e) == nil && e.Message != "" {
		return e.Message
	}
	if s := strings.TrimSpace(string(raw)); s != "" && len(s) < 500 {
		return s
	}
	return fallback
}

func bearerToken(cfg *rest.Config) (string, error) {
	if cfg.BearerTokenFile != "" {
		b, err := os.ReadFile(cfg.BearerTokenFile)
		if err != nil {
			return "", fmt.Errorf("read service account token: %w", err)
		}
		return strings.TrimSpace(string(b)), nil
	}
	if cfg.BearerToken != "" {
		return cfg.BearerToken, nil
	}
	return "", fmt.Errorf("no bearer token available for argo-server")
}

// mapKubeErr turns API errors into the domain's sentinel errors.
func mapKubeErr(err error) error {
	switch {
	case err == nil:
		return nil
	case apierrors.IsNotFound(err):
		return fmt.Errorf("%w: %v", domain.ErrNotFound, err)
	case apierrors.IsConflict(err), apierrors.IsAlreadyExists(err):
		return fmt.Errorf("%w: %v", domain.ErrConflict, err)
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		return fmt.Errorf("%w: %v", domain.ErrInvalid, err)
	case apierrors.IsForbidden(err):
		return fmt.Errorf("%w: Tantilium lacks permission on this cluster: %v", domain.ErrUnavailable, err)
	default:
		return fmt.Errorf("%w: %v", domain.ErrUnavailable, err)
	}
}

// MapKubeErr is mapKubeErr for the data-plane adapter.
func MapKubeErr(err error) error { return mapKubeErr(err) }
