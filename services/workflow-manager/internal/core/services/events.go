package services

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
)

// EventsConfig is where pipelines' Argo Events objects live. One shared
// namespace (one EventBus) serves every tenant: per-tenant EventBuses would
// mean a JetStream cluster per tenant. Tenants never touch it -- every
// object in it is compiled here -- and its Sensor account can only create
// Workflows, which the data controller only runs from KubeOpera templates.
type EventsConfig struct {
	Namespace     string // e.g. kubeopera-pipeline-events
	SensorAccount string // ServiceAccount Sensors run as
	PublicHost    string // webhook host, e.g. events.example.com
	TLSSecret     string // certificate for PublicHost
	IngressClass  string
}

// Enabled reports whether event triggers can be offered at all.
func (c EventsConfig) Enabled() bool { return c.Namespace != "" && c.SensorAccount != "" }

const webhookPort = 12000

var (
	triggerNameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,18}[a-z0-9])?$`)
	dataPathRe    = regexp.MustCompile(`^(body|context|header)(\.[A-Za-z0-9_\-]+)+$`)
	brokerRe      = regexp.MustCompile(`^[A-Za-z0-9.\-]+:[0-9]{2,5}$`)
	queueRe       = regexp.MustCompile(`^[A-Za-z0-9_\-]{1,80}(\.fifo)?$`)
	regionRe      = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]$`)
	topicRe       = regexp.MustCompile(`^[A-Za-z0-9._\-]{1,249}$`)
)

var saslMechanisms = map[string]bool{"PLAIN": true, "SCRAM-SHA-256": true, "SCRAM-SHA-512": true}

// EventObjectsBase names a pipeline's objects in the events namespace:
// short (the EventSource's Service is "<base>-eventsource-svc") and
// unique per pipeline.
func EventObjectsBase(pipelineID string) string {
	return "dp-" + strings.ReplaceAll(pipelineID, "-", "")[:12]
}

// WebhookURL is where a webhook trigger listens.
func WebhookURL(cfg EventsConfig, pipelineID, trigger string) string {
	return fmt.Sprintf("https://%s/pipelines/%s/%s", cfg.PublicHost, pipelineID, trigger)
}

// ValidateTriggers checks a pipeline's triggers against its declared
// parameters and the tenant's secrets (with their key names).
func ValidateTriggers(triggers []domain.EventTrigger, params map[string]bool, secretKeys map[string][]string, cfg EventsConfig) []string {
	var errs []string
	add := func(format string, a ...interface{}) { errs = append(errs, fmt.Sprintf(format, a...)) }
	if len(triggers) == 0 {
		return nil
	}
	if !cfg.Enabled() {
		return []string{"event triggers aren't enabled on this installation"}
	}
	if len(triggers) > 5 {
		add("at most 5 triggers")
	}
	needKeys := func(where, secret string, keys ...string) {
		have, ok := secretKeys[secret]
		if !ok {
			add("%s: unknown secret %q", where, secret)
			return
		}
		for _, k := range keys {
			if !contains(have, k) {
				add("%s: secret %q has no %s", where, secret, k)
			}
		}
	}
	seen := map[string]bool{}
	for _, t := range triggers {
		where := fmt.Sprintf("trigger %q", t.Name)
		if !triggerNameRe.MatchString(t.Name) {
			add("%s: names are 1-20 lowercase letters, digits or '-'", where)
		}
		if seen[t.Name] {
			add("%s is declared twice", where)
		}
		seen[t.Name] = true
		switch t.Type {
		case domain.TriggerWebhook:
			if cfg.PublicHost == "" {
				add("%s: webhook triggers aren't enabled on this installation", where)
			}
		case domain.TriggerSQS:
			q := t.SQS
			if q == nil {
				add("%s: SQS settings are required", where)
				break
			}
			if !queueRe.MatchString(q.Queue) {
				add("%s: queue must be an SQS queue name", where)
			}
			if !regionRe.MatchString(q.Region) {
				add("%s: region must look like eu-west-2", where)
			}
			needKeys(where, q.Secret, "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY")
			if q.KeyFilter != "" {
				if _, err := regexp.Compile(q.KeyFilter); err != nil || len(q.KeyFilter) > 256 {
					add("%s: the object key filter isn't a valid regular expression", where)
				}
			}
		case domain.TriggerKafka:
			k := t.Kafka
			if k == nil {
				add("%s: Kafka settings are required", where)
				break
			}
			if len(k.Brokers) == 0 || len(k.Brokers) > 10 {
				add("%s: 1-10 brokers (host:port)", where)
			}
			for _, b := range k.Brokers {
				if !brokerRe.MatchString(b) {
					add("%s: broker %q must be host:port", where, b)
				}
			}
			if !topicRe.MatchString(k.Topic) {
				add("%s: invalid topic", where)
			}
			if k.ConsumerGroup != "" && !topicRe.MatchString(k.ConsumerGroup) {
				add("%s: invalid consumer group", where)
			}
			if k.Secret != "" {
				needKeys(where, k.Secret, "KAFKA_USERNAME", "KAFKA_PASSWORD")
				if k.SASLMechanism != "" && !saslMechanisms[k.SASLMechanism] {
					add("%s: SASL mechanism must be PLAIN, SCRAM-SHA-256 or SCRAM-SHA-512", where)
				}
			}
		default:
			add("%s: type must be webhook, sqs or kafka", where)
		}
		for _, p := range t.Parameters {
			if !params[p.Name] {
				add("%s sets undeclared parameter %q", where, p.Name)
			}
			if !dataPathRe.MatchString(p.Path) || len(p.Path) > 256 {
				add("%s: event path %q must look like body.Records.0.s3.object.key", where, p.Path)
			}
		}
	}
	return errs
}

// EventsInput is what CompileEvents needs; Secrets are the copies of the
// tenant data secrets the event sources reference (name -> data) and
// WebhookToken the pipeline's webhook bearer token.
type EventsInput struct {
	Pipeline     *domain.DataPipeline
	TemplateName string
	Version      int
	Defaults     map[string]string // declared parameters' defaults
	Secrets      map[string]map[string][]byte
	WebhookToken string
}

// CompileEvents builds a pipeline's Argo Events objects: one Secret per
// referenced data secret (and the webhook token), one EventSource holding
// every trigger's event, one Sensor creating a run Workflow per event, and
// -- for webhooks -- an Ingress on the public events host. An empty result
// means "none": the plane deletes whatever the pipeline had.
func CompileEvents(cfg EventsConfig, in EventsInput) []map[string]interface{} {
	p := in.Pipeline
	if len(p.Triggers) == 0 {
		return nil
	}
	base := EventObjectsBase(p.ID)
	labels := map[string]interface{}{
		LabelManagedBy: ManagedByValue, LabelTenantID: p.TenantID, LabelPipelineID: p.ID,
	}
	meta := func(name string) map[string]interface{} {
		return map[string]interface{}{"name": name, "namespace": cfg.Namespace, "labels": copyMap(labels)}
	}
	secretName := func(name string) string { return base + "-" + name }
	selector := func(secret, key string) map[string]interface{} {
		return map[string]interface{}{"name": secretName(secret), "key": key}
	}

	var objs []map[string]interface{}
	names := make([]string, 0, len(in.Secrets))
	for n := range in.Secrets {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		data := map[string]interface{}{}
		for k, v := range in.Secrets[n] {
			data[k] = string(v)
		}
		objs = append(objs, map[string]interface{}{
			"apiVersion": "v1", "kind": "Secret", "metadata": meta(secretName(n)), "type": "Opaque", "stringData": data,
		})
	}

	webhooks, sqs, kafka := map[string]interface{}{}, map[string]interface{}{}, map[string]interface{}{}
	var deps, triggers []interface{}
	for _, t := range p.Triggers {
		switch t.Type {
		case domain.TriggerWebhook:
			webhooks[t.Name] = map[string]interface{}{
				"port": fmt.Sprint(webhookPort), "endpoint": "/" + t.Name, "method": "POST",
				"authSecret": selector("webhook", "token"),
			}
		case domain.TriggerSQS:
			sqs[t.Name] = map[string]interface{}{
				"region": t.SQS.Region, "queue": t.SQS.Queue, "waitTimeSeconds": int64(20), "jsonBody": true,
				"accessKey": selector(t.SQS.Secret, "AWS_ACCESS_KEY_ID"),
				"secretKey": selector(t.SQS.Secret, "AWS_SECRET_ACCESS_KEY"),
			}
		case domain.TriggerKafka:
			group := t.Kafka.ConsumerGroup
			if group == "" {
				group = base + "-" + t.Name
			}
			k := map[string]interface{}{
				"url": strings.Join(t.Kafka.Brokers, ","), "topic": t.Kafka.Topic, "jsonBody": true,
				"consumerGroup": map[string]interface{}{"groupName": group},
			}
			if t.Kafka.TLS {
				k["tls"] = map[string]interface{}{"enabled": true}
			}
			if t.Kafka.Secret != "" {
				mech := t.Kafka.SASLMechanism
				if mech == "" {
					mech = "PLAIN"
				}
				k["sasl"] = map[string]interface{}{
					"mechanism":      mech,
					"userSecret":     selector(t.Kafka.Secret, "KAFKA_USERNAME"),
					"passwordSecret": selector(t.Kafka.Secret, "KAFKA_PASSWORD"),
				}
			}
			kafka[t.Name] = k
		}

		dep := map[string]interface{}{"name": t.Name, "eventSourceName": base, "eventName": t.Name}
		if t.Type == domain.TriggerSQS && t.SQS.KeyFilter != "" {
			dep["filters"] = map[string]interface{}{"data": []interface{}{map[string]interface{}{
				"path": "body.Records.0.s3.object.key", "type": "string", "value": []interface{}{t.SQS.KeyFilter},
			}}}
		}
		deps = append(deps, dep)

		// The run Workflow is the same reference-only Workflow a manual run
		// submits; event fields land in its arguments.
		params := map[string]string{}
		for _, tp := range t.Parameters {
			params[tp.Name] = in.Defaults[tp.Name]
		}
		wf := BuildRunWorkflow(p, in.Version, in.TemplateName, "event-"+t.Name, params)
		order := make([]string, 0, len(params))
		for k := range params {
			order = append(order, k)
		}
		sort.Strings(order)
		var mapped []interface{}
		for _, tp := range t.Parameters {
			idx := sort.SearchStrings(order, tp.Name)
			mapped = append(mapped, map[string]interface{}{
				"src":  map[string]interface{}{"dependencyName": t.Name, "dataKey": tp.Path, "value": in.Defaults[tp.Name]},
				"dest": fmt.Sprintf("spec.arguments.parameters.%d.value", idx),
			})
		}
		k8s := map[string]interface{}{"operation": "create", "source": map[string]interface{}{"resource": wf}}
		if len(mapped) > 0 {
			k8s["parameters"] = mapped
		}
		triggers = append(triggers, map[string]interface{}{
			"template":      map[string]interface{}{"name": "run-" + t.Name, "conditions": t.Name, "k8s": k8s},
			"retryStrategy": map[string]interface{}{"steps": int64(3), "duration": "10s"},
		})
	}

	esSpec := map[string]interface{}{"eventBusName": "default"}
	if len(webhooks) > 0 {
		esSpec["webhook"] = webhooks
		esSpec["service"] = map[string]interface{}{"ports": []interface{}{map[string]interface{}{"port": int64(webhookPort), "targetPort": int64(webhookPort)}}}
		objs = append(objs, map[string]interface{}{
			"apiVersion": "v1", "kind": "Secret", "metadata": meta(secretName("webhook")), "type": "Opaque",
			"stringData": map[string]interface{}{"token": in.WebhookToken},
		})
	}
	if len(sqs) > 0 {
		esSpec["sqs"] = sqs
	}
	if len(kafka) > 0 {
		esSpec["kafka"] = kafka
	}
	objs = append(objs,
		map[string]interface{}{"apiVersion": "argoproj.io/v1alpha1", "kind": "EventSource", "metadata": meta(base), "spec": esSpec},
		map[string]interface{}{"apiVersion": "argoproj.io/v1alpha1", "kind": "Sensor", "metadata": meta(base), "spec": map[string]interface{}{
			"eventBusName": "default",
			"template":     map[string]interface{}{"serviceAccountName": cfg.SensorAccount},
			"dependencies": deps,
			"triggers":     triggers,
		}},
	)

	if len(webhooks) > 0 {
		ing := meta(base)
		ing["annotations"] = map[string]interface{}{
			"nginx.ingress.kubernetes.io/use-regex":       "true",
			"nginx.ingress.kubernetes.io/rewrite-target":  "/$2",
			"nginx.ingress.kubernetes.io/ssl-redirect":    "true",
			"nginx.ingress.kubernetes.io/proxy-body-size": "1m",
		}
		spec := map[string]interface{}{
			"rules": []interface{}{map[string]interface{}{
				"host": cfg.PublicHost,
				"http": map[string]interface{}{"paths": []interface{}{map[string]interface{}{
					"path":     fmt.Sprintf("/pipelines/%s(/|$)(.*)", p.ID),
					"pathType": "ImplementationSpecific",
					"backend": map[string]interface{}{"service": map[string]interface{}{
						"name": base + "-eventsource-svc", "port": map[string]interface{}{"number": int64(webhookPort)},
					}},
				}}},
			}},
		}
		if cfg.IngressClass != "" {
			spec["ingressClassName"] = cfg.IngressClass
		}
		if cfg.TLSSecret != "" {
			spec["tls"] = []interface{}{map[string]interface{}{"hosts": []interface{}{cfg.PublicHost}, "secretName": cfg.TLSSecret}}
		}
		objs = append(objs, map[string]interface{}{"apiVersion": "networking.k8s.io/v1", "kind": "Ingress", "metadata": ing, "spec": spec})
	}
	return objs
}

func copyMap(m map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
