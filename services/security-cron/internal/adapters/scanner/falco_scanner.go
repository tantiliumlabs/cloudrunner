package scanner

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/core/domain"
)

type FalcoScanner struct {
	clientset *kubernetes.Clientset
	// Namespace and label selector can be configured later; keep defaults for now.
}

func NewFalcoScanner() (*FalcoScanner, error) {
	cfg, err := restConfigFromEnv()
	if err != nil {
		return nil, err
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("create kubernetes clientset: %w", err)
	}
	return &FalcoScanner{clientset: cs}, nil
}

// Scan tails recent Falco pod logs and converts JSON lines into FalcoEvent payloads.
// This expects Falco to be configured with JSON output (common with sidekick setups).
func (s *FalcoScanner) Scan(ctx context.Context) ([]*domain.FalcoEvent, error) {
	namespaces := []string{"falco", "security", "kube-system", "default"}
	selectors := []string{
		"app=falco",
		"app.kubernetes.io/name=falco",
		"app.kubernetes.io/instance=falco",
	}

	var pod *corev1.Pod
	for _, ns := range namespaces {
		for _, sel := range selectors {
			pods, err := s.clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: sel})
			if err != nil {
				continue
			}
			for i := range pods.Items {
				candidate := &pods.Items[i]
				if candidate.Status.Phase == corev1.PodRunning {
					pod = candidate
					break
				}
			}
			if pod != nil {
				break
			}
		}
		if pod != nil {
			break
		}
	}
	if pod == nil {
		return nil, fmt.Errorf("no running falco pod found")
	}

	tail := int64(200)
	opts := &corev1.PodLogOptions{TailLines: &tail}
	raw, err := s.clientset.CoreV1().Pods(pod.Namespace).GetLogs(pod.Name, opts).Do(ctx).Raw()
	if err != nil {
		return nil, fmt.Errorf("fetch falco logs: %w", err)
	}

	events := make([]*domain.FalcoEvent, 0, 50)
	scanner := bufio.NewScanner(strings.NewReader(string(raw)))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		event := parseFalcoLine(line)
		if event == nil {
			continue
		}
		events = append(events, event)
		if len(events) >= 50 {
			break
		}
	}
	return events, nil
}

type falcoJSON struct {
	Rule         string                 `json:"rule"`
	Priority     string                 `json:"priority"`
	Output       string                 `json:"output"`
	Time         any                    `json:"time"`
	OutputFields map[string]any         `json:"output_fields"`
	Tags         []string               `json:"tags"`
	K8S          map[string]any         `json:"k8s"`
	Fields       map[string]interface{} `json:"fields"`
}

func parseFalcoLine(line string) *domain.FalcoEvent {
	var parsed falcoJSON
	if err := json.Unmarshal([]byte(line), &parsed); err != nil {
		// Fallback: synthesize minimal event from plain-text line.
		return &domain.FalcoEvent{
			Rule:     "falco",
			Priority: "WARNING",
			Output:   line,
			Time:     time.Now().UTC(),
			Tags:     nil,
		}
	}

	timeVal := time.Now().UTC()
	switch v := parsed.Time.(type) {
	case string:
		if ts, err := time.Parse(time.RFC3339Nano, v); err == nil {
			timeVal = ts
		} else if ts, err := time.Parse(time.RFC3339, v); err == nil {
			timeVal = ts
		}
	case float64:
		timeVal = time.Unix(int64(v), 0).UTC()
	}

	outFields := map[string]string{}
	for k, v := range parsed.OutputFields {
		outFields[k] = fmt.Sprintf("%v", v)
	}

	priority := strings.ToUpper(strings.TrimSpace(parsed.Priority))
	if priority == "" {
		priority = "WARNING"
	}
	rule := strings.TrimSpace(parsed.Rule)
	if rule == "" {
		rule = "falco"
	}

	return &domain.FalcoEvent{
		Rule:         rule,
		Priority:     priority,
		Output:       parsed.Output,
		Time:         timeVal,
		OutputFields: outFields,
		Tags:         parsed.Tags,
	}
}
