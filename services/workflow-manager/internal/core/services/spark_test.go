package services

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/yaml"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
)

func sparkSpec() domain.PipelineSpec {
	return domain.PipelineSpec{
		Parameters: []domain.Parameter{{Name: "run-date", Value: "2026-10-01"}},
		Steps: []domain.Step{
			{Name: "validate", Image: "validator:1"},
			{Name: "transform", Kind: domain.StepSpark, Dependencies: []string{"validate"}, SecretRefs: []string{"warehouse"},
				Spark: &domain.SparkStep{Type: "Python", Image: "spark-runner:3.5.0", MainApplicationFile: "local:///app/transform_job.py",
					Arguments: []string{"--date={{workflow.parameters.run-date}}"}, SparkVersion: "3.5.0",
					SparkConf: map[string]string{"spark.sql.shuffle.partitions": "64"}, ExecutorInstances: 3, ExecutorMemory: "4g"},
				Retry: &domain.RetryPolicy{Limit: 2}},
			// The spec's own shape: spark-submit --deploy-mode cluster from a container.
			{Name: "submit", Image: "spark-runner:3.5.0", Dependencies: []string{"transform"}, SparkSubmit: true,
				Command: []string{"spark-submit"},
				Args:    []string{"--master=k8s://https://kubernetes.default.svc", "--deploy-mode=cluster", "/app/report.py"}},
		},
	}
}

func TestCompile_SparkStepsPassTheValidator(t *testing.T) {
	obj := compileETL(t, sparkSpec())
	_ = runtime.DeepCopyJSON(obj)
	if errs := ValidateTemplate(obj, ValidateInput{Namespace: testNS, Secrets: testSecrets, Limits: testLimits}); len(errs) > 0 {
		t.Fatalf("compiled Spark template fails the allowlist: %v", errs)
	}

	res := templateByName(t, obj, "step-transform")["resource"].(map[string]interface{})
	if res["action"] != "create" || res["setOwnerReference"] != true || !strings.Contains(res["failureCondition"].(string), "FAILED") {
		t.Fatalf("resource template = %v", res)
	}
	var app map[string]interface{}
	if err := yaml.Unmarshal([]byte(res["manifest"].(string)), &app); err != nil {
		t.Fatal(err)
	}
	spec := app["spec"].(map[string]interface{})
	driver := spec["driver"].(map[string]interface{})
	if app["kind"] != "SparkApplication" || spec["mode"] != "cluster" || driver["serviceAccount"] != SparkDriverServiceAccount {
		t.Fatalf("SparkApplication = %v", app)
	}
	if driver["envFrom"] == nil {
		t.Fatal("secrets not passed to the driver")
	}
	if spec["executor"].(map[string]interface{})["instances"].(float64) != 3 {
		t.Fatalf("executor = %v", spec["executor"])
	}

	submit := templateByName(t, obj, "step-submit")
	if submit["serviceAccountName"] != SparkSubmitterServiceAccount || submit["automountServiceAccountToken"] != true {
		t.Fatalf("spark-submit step identity = %v", submit)
	}
	env := submit["container"].(map[string]interface{})["env"].([]interface{})
	if len(env) != 2 {
		t.Fatalf("spark-submit env = %v", env)
	}
	// Ordinary steps still get no token.
	if v, ok := templateByName(t, obj, "step-validate")["serviceAccountName"]; ok {
		t.Fatalf("plain step got an identity: %v", v)
	}
}

func TestValidateSpec_SparkProblems(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*domain.Step)
		want   string
	}{
		{"no spark settings", func(s *domain.Step) { s.Spark = nil }, "needs its Spark application settings"},
		{"identity override", func(s *domain.Step) {
			s.Spark.SparkConf = map[string]string{"spark.kubernetes.authenticate.driver.serviceAccountName": "default"}
		}, "isn't allowed"},
		{"namespace override", func(s *domain.Step) {
			s.Spark.SparkConf = map[string]string{"spark.kubernetes.namespace": "kube-system"}
		}, "isn't allowed"},
		{"artifacts", func(s *domain.Step) { s.OutputArtifacts = []domain.OutputArtifact{{Name: "x", Path: "/x"}} }, "directly"},
		{"bad version", func(s *domain.Step) { s.Spark.SparkVersion = "latest" }, "Spark version"},
		{"scala needs a class", func(s *domain.Step) { s.Spark.Type = "Scala" }, "main class"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := sparkSpec()
			tc.mutate(&spec.Steps[1])
			errs := ValidateSpec(spec, testSecrets, testLimits)
			if !strings.Contains(strings.Join(errs, "\n"), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, errs)
			}
		})
	}
}

func TestValidateTemplate_SparkResourceRules(t *testing.T) {
	base := compileETL(t, sparkSpec())
	manifestOf := func(obj map[string]interface{}) map[string]interface{} {
		return templateByName(t, obj, "step-transform")["resource"].(map[string]interface{})
	}
	cases := []struct {
		name   string
		mutate func(obj map[string]interface{})
		want   string
	}{
		{"driver identity", func(obj map[string]interface{}) {
			r := manifestOf(obj)
			r["manifest"] = strings.Replace(r["manifest"].(string), "serviceAccount: spark-driver", "serviceAccount: default", 1)
		}, "serviceAccount must be spark-driver"},
		{"other namespace", func(obj map[string]interface{}) {
			r := manifestOf(obj)
			r["manifest"] = strings.Replace(r["manifest"].(string), "metadata:\n", "metadata:\n  namespace: kube-system\n", 1)
		}, "must stay in"},
		{"privileged driver", func(obj map[string]interface{}) {
			r := manifestOf(obj)
			r["manifest"] = strings.Replace(r["manifest"].(string), "  driver:\n", "  driver:\n    securityContext:\n      privileged: true\n", 1)
		}, "privileged"},
		{"not owned", func(obj map[string]interface{}) { manifestOf(obj)["setOwnerReference"] = false }, "setOwnerReference"},
		{"delete action", func(obj map[string]interface{}) { manifestOf(obj)["action"] = "delete" }, "only action create"},
		{"other account on a step", func(obj map[string]interface{}) {
			templateByName(t, obj, "step-submit")["serviceAccountName"] = "argo-admin"
		}, "serviceAccountName may only be"},
		{"token without the submitter", func(obj map[string]interface{}) {
			s := templateByName(t, obj, "step-validate")
			s["automountServiceAccountToken"] = true
		}, "automountServiceAccountToken is only allowed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			obj := runtime.DeepCopyJSON(base)
			tc.mutate(obj)
			errs := ValidateTemplate(obj, ValidateInput{Namespace: testNS, Secrets: testSecrets, Limits: testLimits})
			if !strings.Contains(strings.Join(errs, "\n"), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, errs)
			}
		})
	}
}
