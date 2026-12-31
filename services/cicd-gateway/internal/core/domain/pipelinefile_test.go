package domain

import (
	"strings"
	"testing"
)

const sampleFile = `
version: 1
defaults:
  gitops: {repository: https://github.com/example/gitops.git}
  test: {image: golang:1.26-alpine, command: go test ./...}
pipelines:
  - name: content-service
    paths: [content-service/**]
    context: content-service
    image: ghcr.io/example/content-service
    environments:
      - name: dev
        path: fluxcd/apps/content-api/overlays/development/kustomization.yaml
        namespace: kubeopera-admin
        deployment: content-api
  - name: job-service
    paths: [job-service/**]
    context: job-service
    image: ghcr.io/example/job-service
    pull_requests: false
    test: {image: golang:1.26, command: go vet ./...}
`

func TestParsePipelineFile(t *testing.T) {
	ps, err := ParsePipelineFile("example/monorepo", []byte(sampleFile))
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 2 {
		t.Fatalf("got %d pipelines", len(ps))
	}
	c := ps[0]
	if c.Engine != EngineArgo || c.Provider != ProviderGitHub || c.Branch != "main" || c.DockerfilePath != "Dockerfile" ||
		c.BuildContext != "content-service" || c.ImageRepo != "ghcr.io/example/content-service" ||
		c.TestImage != "golang:1.26-alpine" || !c.TriggersOnEvent("pull_request") || !c.TriggersOnEvent("push") {
		t.Fatalf("content-service: %+v", c)
	}
	e := c.Environments[0]
	if !e.IsGitops() || e.GitopsRepository != "example/gitops" || e.GitopsBranch != "main" ||
		e.ImageName != "ghcr.io/example/content-service" || e.Deployment != "content-api" || e.Position != 0 {
		t.Fatalf("content-service env: %+v", e)
	}
	j := ps[1]
	if j.TriggersOnEvent("pull_request") || j.TestImage != "golang:1.26" || len(j.Environments) != 0 {
		t.Fatalf("job-service: %+v", j)
	}
}

func TestParsePipelineFile_Rejects(t *testing.T) {
	cases := map[string]string{
		"version":   "version: 2\npipelines: [{name: a, image: x}]",
		"empty":     "version: 1\npipelines: []",
		"typo":      "version: 1\npipelines: [{name: a, image: x, pathz: [a]}]",
		"name":      "version: 1\npipelines: [{name: A_b, image: x}]",
		"duplicate": "version: 1\npipelines: [{name: a, image: x}, {name: a, image: y}]",
		"image":     "version: 1\npipelines: [{name: a}]",
	}
	for name, doc := range cases {
		if _, err := ParsePipelineFile("o/r", []byte(doc)); err == nil || !strings.Contains(err.Error(), PipelineFilePath) {
			t.Errorf("%s: want an error naming the file, got %v", name, err)
		}
	}
}
