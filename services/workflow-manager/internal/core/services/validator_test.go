package services

import (
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

const validYAML = `
apiVersion: argoproj.io/v1alpha1
kind: WorkflowTemplate
metadata:
  name: whatever
spec:
  entrypoint: main
  arguments:
    parameters:
      - name: day
        value: "2026-10-01"
  templates:
    - name: main
      dag:
        tasks:
          - name: extract
            template: extract
          - name: load
            template: load
            dependencies: [extract]
            arguments:
              artifacts:
                - name: data
                  from: "{{tasks.extract.outputs.artifacts.data}}"
    - name: extract
      outputs:
        artifacts:
          - name: data
            path: /tmp/data
      script:
        image: python:3.12-slim
        command: [python]
        source: print("hi")
        envFrom:
          - secretRef:
              name: ds-warehouse
    - name: load
      inputs:
        artifacts:
          - name: data
            path: /tmp/data
      container:
        image: loader:1
        volumeMounts:
          - name: scratch
            mountPath: /scratch
      volumes:
        - name: scratch
          emptyDir: {}
`

func parseForced(t *testing.T, doc string) map[string]interface{} {
	t.Helper()
	var obj map[string]interface{}
	if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
		t.Fatal(err)
	}
	obj = jsonRoundTrip(obj)
	ForceTemplate(obj, testNS, "dp-etl-v1", PipelineLabels("tenant-a", "p1", 1))
	return obj
}

func TestValidateTemplate_ValidYAMLPasses(t *testing.T) {
	obj := parseForced(t, validYAML)
	if errs := ValidateTemplate(obj, ValidateInput{Namespace: testNS, Secrets: map[string]bool{"warehouse": true}, Limits: testLimits}); len(errs) > 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
}

func TestForceTemplate_OverridesIdentity(t *testing.T) {
	obj := parseForced(t, strings.Replace(validYAML, "  entrypoint: main\n",
		"  entrypoint: main\n  serviceAccountName: argo-admin\n  automountServiceAccountToken: true\n  executor:\n    serviceAccountName: argo-admin\n", 1))
	spec := obj["spec"].(map[string]interface{})
	if spec["serviceAccountName"] != ExecutorServiceAccount || spec["automountServiceAccountToken"] != false ||
		spec["executor"].(map[string]interface{})["serviceAccountName"] != ExecutorServiceAccount {
		t.Fatalf("tenant-chosen identity survived: %v", spec)
	}
	if obj["metadata"].(map[string]interface{})["namespace"] != testNS {
		t.Fatal("namespace not forced")
	}
}

func TestValidateTemplate_RejectsUnsafeConstructs(t *testing.T) {
	secrets := map[string]bool{"warehouse": true}
	cases := []struct {
		name, from, to, want string
	}{
		{"privileged", "        image: loader:1\n", "        image: loader:1\n        securityContext:\n          privileged: true\n", "privileged"},
		{"privilege escalation", "        image: loader:1\n", "        image: loader:1\n        securityContext:\n          allowPrivilegeEscalation: true\n", "allowPrivilegeEscalation"},
		{"added capability", "        image: loader:1\n", "        image: loader:1\n        securityContext:\n          capabilities:\n            add: [NET_ADMIN]\n", "capabilities may only be dropped"},
		{"hostPath volume", "          emptyDir: {}\n", "          hostPath:\n            path: /\n", "hostPath"},
		{"pvc volume", "          emptyDir: {}\n", "          persistentVolumeClaim:\n            claimName: x\n", "persistentVolumeClaim"},
		{"non-Spark resource template", "\n    - name: load\n      inputs:", "\n    - name: evil\n      resource:\n        action: create\n        manifest: '{}'\n    - name: load\n      inputs:", "only sparkoperator.k8s.io/v1beta2 SparkApplication"},
		{"http template", "\n    - name: load\n      inputs:", "\n    - name: evil\n      http:\n        url: http://x\n    - name: load\n      inputs:", "http isn't allowed"},
		{"podSpecPatch", "  entrypoint: main\n", "  entrypoint: main\n  podSpecPatch: '{}'\n", "podSpecPatch"},
		{"nodeSelector", "        image: loader:1\n", "        image: loader:1\n      nodeSelector:\n        role: system\n", "nodeSelector"},
		{"other tenant secret", "              name: ds-warehouse\n", "              name: ds-other\n", "isn't one of this tenant's data secrets"},
		{"artifact creds", "              name: ds-warehouse\n", "              name: artifact-creds\n", "isn't one of this tenant's data secrets"},
		{"configMapRef", "          - secretRef:\n              name: ds-warehouse\n", "          - configMapRef:\n              name: x\n", "configMapRef"},
		{"undeclared mount", "            mountPath: /scratch\n", "            mountPath: /scratch\n          - name: host\n            mountPath: /host\n", "undeclared volume"},
		{"over memory max", "        image: loader:1\n", "        image: loader:1\n        resources:\n          limits:\n            memory: 64Gi\n", "exceeds the per-step maximum"},
		{"privileged in templateDefaults", "  entrypoint: main\n", "  entrypoint: main\n  templateDefaults:\n    container:\n      image: x\n      securityContext:\n        privileged: true\n", "privileged"},
		{"unknown spec key", "  entrypoint: main\n", "  entrypoint: main\n  hostNetwork: true\n", "hostNetwork"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(validYAML, tc.from) {
				t.Fatalf("fixture has no %q", tc.from)
			}
			obj := parseForced(t, strings.Replace(validYAML, tc.from, tc.to, 1))
			errs := ValidateTemplate(obj, ValidateInput{Namespace: testNS, Secrets: secrets, Limits: testLimits})
			if !strings.Contains(strings.Join(errs, "\n"), tc.want) {
				t.Fatalf("want an error containing %q, got %v", tc.want, errs)
			}
		})
	}
}
