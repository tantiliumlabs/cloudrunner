// Package argo implements ports.WorkflowEngine on Argo Workflows, without
// the Argo Go SDK: Workflows are plain custom resources (dynamic client),
// and the one operation with no CRD-level equivalent -- resuming a single
// suspended node -- goes through argo-server's REST API.
package argo

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/ports"
)

// Namespace is where pipeline Workflows run -- the same host namespace as
// the per-tenant registry push and git Secrets they mount.
const Namespace = "kubeopera-builds"

// WorkflowTemplateName is the template every run is submitted from
// (fluxcd apps/argo-ci/base/workflowtemplate.yaml).
const WorkflowTemplateName = "kubeopera-ci-pipeline"

const (
	labelRunID      = "kubeopera.io/run-id"
	labelPipelineID = "kubeopera.io/pipeline-id"
	labelTenantID   = "kubeopera.io/tenant-id"
	labelWorkflow   = "workflows.argoproj.io/workflow"
	annotationNode  = "workflows.argoproj.io/node-id"
)

var workflowGVR = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "workflows"}

// Engine is the Argo Workflows ports.WorkflowEngine.
type Engine struct {
	dyn       dynamic.Interface
	core      kubernetes.Interface
	serverURL string
	cfg       *rest.Config
	http      *http.Client
}

// NewEngine builds an Engine. serverURL is argo-server's in-cluster base
// URL (e.g. http://argo-workflows-server.kubeopera-builds:2746); without
// it approvals can't be resumed, everything else still works.
func NewEngine(cfg *rest.Config, serverURL string) (*Engine, error) {
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("dynamic client: %w", err)
	}
	core, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("clientset: %w", err)
	}
	return &Engine{
		dyn:       dyn,
		core:      core,
		serverURL: strings.TrimRight(serverURL, "/"),
		cfg:       cfg,
		http:      &http.Client{Timeout: 15 * time.Second},
	}, nil
}

func (e *Engine) workflows() dynamic.ResourceInterface {
	return e.dyn.Resource(workflowGVR).Namespace(Namespace)
}

func (e *Engine) Submit(ctx context.Context, s ports.WorkflowSubmission) (string, error) {
	names := make([]string, 0, len(s.Parameters))
	for k := range s.Parameters {
		names = append(names, k)
	}
	sort.Strings(names)
	params := make([]interface{}, 0, len(names))
	for _, k := range names {
		params = append(params, map[string]interface{}{"name": k, "value": s.Parameters[k]})
	}

	wf := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Workflow",
		"metadata": map[string]interface{}{
			"generateName": "ci-",
			"namespace":    Namespace,
			"labels": map[string]interface{}{
				labelRunID:      s.RunID,
				labelPipelineID: s.PipelineID,
				labelTenantID:   s.TenantID,
			},
		},
		"spec": map[string]interface{}{
			"workflowTemplateRef": map[string]interface{}{"name": WorkflowTemplateName},
			"arguments":           map[string]interface{}{"parameters": params},
		},
	}}
	created, err := e.workflows().Create(ctx, wf, metav1.CreateOptions{})
	if err != nil {
		return "", err
	}
	return created.GetName(), nil
}

// Resume releases the approval node for env via argo-server (client auth
// mode: it acts with this service's own ServiceAccount token).
func (e *Engine) Resume(ctx context.Context, workflowName, env string) error {
	if e.serverURL == "" {
		return fmt.Errorf("ARGO_SERVER_URL is not configured")
	}
	body, _ := json.Marshal(map[string]string{
		"name":              workflowName,
		"namespace":         Namespace,
		"nodeFieldSelector": "templateName=approval,inputs.parameters.env.value=" + env,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPut,
		fmt.Sprintf("%s/api/v1/workflows/%s/%s/resume", e.serverURL, Namespace, workflowName), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	token, err := e.bearerToken()
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := e.http.Do(req)
	if err != nil {
		return fmt.Errorf("argo-server unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("argo-server resume returned %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

// bearerToken re-reads the projected ServiceAccount token on every call --
// it's rotated on disk.
func (e *Engine) bearerToken() (string, error) {
	if e.cfg.BearerTokenFile != "" {
		b, err := os.ReadFile(e.cfg.BearerTokenFile)
		if err != nil {
			return "", fmt.Errorf("read service account token: %w", err)
		}
		return strings.TrimSpace(string(b)), nil
	}
	if e.cfg.BearerToken != "" {
		return e.cfg.BearerToken, nil
	}
	return "", fmt.Errorf("no bearer token available for argo-server")
}

// shutdown sets spec.shutdown, Argo's own CRD-level stop/terminate switch
// (what `argo stop` / `argo terminate` do).
func (e *Engine) shutdown(ctx context.Context, workflowName, strategy string) error {
	patch := []byte(fmt.Sprintf(`{"spec":{"shutdown":%q}}`, strategy))
	_, err := e.workflows().Patch(ctx, workflowName, types.MergePatchType, patch, metav1.PatchOptions{})
	return err
}

func (e *Engine) Stop(ctx context.Context, workflowName string) error {
	return e.shutdown(ctx, workflowName, "Stop")
}

func (e *Engine) Terminate(ctx context.Context, workflowName string) error {
	return e.shutdown(ctx, workflowName, "Terminate")
}

func (e *Engine) Get(ctx context.Context, workflowName string) (*ports.WorkflowSnapshot, error) {
	wf, err := e.workflows().Get(ctx, workflowName, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return Snapshot(wf), nil
}

func (e *Engine) Watch(ctx context.Context, handle func(*ports.WorkflowSnapshot)) error {
	factory := dynamicinformer.NewFilteredDynamicSharedInformerFactory(e.dyn, 10*time.Minute, Namespace,
		func(o *metav1.ListOptions) { o.LabelSelector = labelRunID })
	informer := factory.ForResource(workflowGVR).Informer()
	onChange := func(obj interface{}) {
		if u, ok := obj.(*unstructured.Unstructured); ok {
			handle(Snapshot(u))
		}
	}
	if _, err := informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    onChange,
		UpdateFunc: func(_, obj interface{}) { onChange(obj) },
	}); err != nil {
		return err
	}
	factory.Start(ctx.Done())
	<-ctx.Done()
	factory.Shutdown()
	return ctx.Err()
}

// NodeLogs finds the node's pod by Argo's node-id annotation and returns
// its user containers' logs in execution order (for the build step: clone,
// test, then Kaniko). Argo's own init/wait containers are skipped.
func (e *Engine) NodeLogs(ctx context.Context, workflowName string, node ports.WorkflowNode, tail int) (string, error) {
	pods, err := e.core.CoreV1().Pods(Namespace).List(ctx, metav1.ListOptions{LabelSelector: labelWorkflow + "=" + workflowName})
	if err != nil {
		return "", err
	}
	var pod *corev1.Pod
	for i := range pods.Items {
		if pods.Items[i].Annotations[annotationNode] == node.ID {
			pod = &pods.Items[i]
			break
		}
	}
	if pod == nil {
		return "", fmt.Errorf("pod for step %s no longer exists", node.DisplayName)
	}

	var containers []string
	for _, c := range pod.Spec.InitContainers {
		if c.Name != "init" {
			containers = append(containers, c.Name)
		}
	}
	containers = append(containers, "main")

	var buf strings.Builder
	for _, c := range containers {
		opts := &corev1.PodLogOptions{Container: c}
		if tail > 0 {
			t := int64(tail)
			opts.TailLines = &t
		}
		stream, err := e.core.CoreV1().Pods(Namespace).GetLogs(pod.Name, opts).Stream(ctx)
		if err != nil {
			continue // container never started
		}
		data, _ := io.ReadAll(io.LimitReader(stream, 1<<20))
		stream.Close()
		if len(bytes.TrimSpace(data)) == 0 {
			continue
		}
		if len(containers) > 1 {
			fmt.Fprintf(&buf, "── %s ──\n", c)
		}
		buf.Write(data)
		if !bytes.HasSuffix(data, []byte("\n")) {
			buf.WriteByte('\n')
		}
	}
	out := buf.String()
	if tail > 0 {
		out = lastLines(out, tail)
	}
	return out, nil
}

func lastLines(s string, n int) string {
	var lines []string
	sc := bufio.NewScanner(strings.NewReader(s))
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// Snapshot converts a Workflow object to a ports.WorkflowSnapshot.
func Snapshot(u *unstructured.Unstructured) *ports.WorkflowSnapshot {
	s := &ports.WorkflowSnapshot{Name: u.GetName(), RunID: u.GetLabels()[labelRunID]}
	s.Phase, _, _ = unstructured.NestedString(u.Object, "status", "phase")
	s.Message, _, _ = unstructured.NestedString(u.Object, "status", "message")
	s.Shutdown, _, _ = unstructured.NestedString(u.Object, "spec", "shutdown")
	s.StartedAt = nestedTime(u.Object, "status", "startedAt")
	s.FinishedAt = nestedTime(u.Object, "status", "finishedAt")

	nodes, _, _ := unstructured.NestedMap(u.Object, "status", "nodes")
	for id, raw := range nodes {
		m, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		n := ports.WorkflowNode{ID: id}
		n.Name, _, _ = unstructured.NestedString(m, "name")
		n.DisplayName, _, _ = unstructured.NestedString(m, "displayName")
		n.TemplateName, _, _ = unstructured.NestedString(m, "templateName")
		n.Type, _, _ = unstructured.NestedString(m, "type")
		n.Phase, _, _ = unstructured.NestedString(m, "phase")
		n.Message, _, _ = unstructured.NestedString(m, "message")
		n.StartedAt = nestedTime(m, "startedAt")
		n.FinishedAt = nestedTime(m, "finishedAt")
		n.Inputs = parameters(m, "inputs")
		n.Outputs = parameters(m, "outputs")
		if code, ok, _ := unstructured.NestedString(m, "outputs", "exitCode"); ok {
			if c, err := strconv.Atoi(code); err == nil {
				n.ExitCode = &c
			}
		}
		s.Nodes = append(s.Nodes, n)
	}
	sort.Slice(s.Nodes, func(i, j int) bool { return s.Nodes[i].ID < s.Nodes[j].ID })
	return s
}

func parameters(m map[string]interface{}, section string) map[string]string {
	list, _, _ := unstructured.NestedSlice(m, section, "parameters")
	out := map[string]string{}
	for _, p := range list {
		pm, ok := p.(map[string]interface{})
		if !ok {
			continue
		}
		name, _ := pm["name"].(string)
		value, _ := pm["value"].(string)
		if name != "" {
			out[name] = value
		}
	}
	return out
}

func nestedTime(m map[string]interface{}, fields ...string) *time.Time {
	v, ok, _ := unstructured.NestedString(m, fields...)
	if !ok || v == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return nil
	}
	return &t
}
