package domain

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
)

// PipelineFilePath is where a repository declares its platform pipelines.
const PipelineFilePath = ".kubeopera/pipelines.yaml"

// pipelineFile is the schema of PipelineFilePath (version 1).
//
//	version: 1
//	defaults:
//	  branch: main
//	  gitops: {repository: example/gitops, branch: main}
//	  test: {image: golang:1.26-alpine, command: go test ./...}
//	pipelines:
//	  - name: content-service
//	    paths: [content-service/**]
//	    context: content-service
//	    image: ghcr.io/example/content-service
//	    build: {args: {SITE_URL: https://example.com}, tag_suffix: prod} # optional
//	    environments:
//	      - name: dev
//	        path: fluxcd/apps/content-api/overlays/development/kustomization.yaml
//	        namespace: kubeopera-admin
//	        deployment: content-api
type pipelineFile struct {
	Version  int `yaml:"version"`
	Defaults struct {
		Branch string     `yaml:"branch"`
		Gitops fileGitops `yaml:"gitops"`
		Test   *fileTest  `yaml:"test"`
		Scan   *fileScan  `yaml:"scan"`
		Sign   *bool      `yaml:"sign"`
		PR     *bool      `yaml:"pull_requests"`
	} `yaml:"defaults"`
	Pipelines []filePipeline `yaml:"pipelines"`
}

type fileGitops struct {
	Repository string `yaml:"repository"`
	Branch     string `yaml:"branch"`
}

type fileTest struct {
	Image   string `yaml:"image"`
	Command string `yaml:"command"`
}

type fileScan struct {
	Severity      string `yaml:"severity"`
	IgnoreUnfixed *bool  `yaml:"ignore_unfixed"`
}

// fileBuild is how the image is built. Arguments are visible in the image
// and the API: no secrets.
type fileBuild struct {
	Args      map[string]string `yaml:"args"`
	TagSuffix string            `yaml:"tag_suffix"`
}

type filePipeline struct {
	Name         string            `yaml:"name"`
	Branch       string            `yaml:"branch"`
	Paths        []string          `yaml:"paths"`
	Context      string            `yaml:"context"`
	Dockerfile   string            `yaml:"dockerfile"`
	Image        string            `yaml:"image"`
	Build        fileBuild         `yaml:"build"`
	Test         *fileTest         `yaml:"test"`
	Scan         *fileScan         `yaml:"scan"`
	Sign         *bool             `yaml:"sign"`
	PR           *bool             `yaml:"pull_requests"`
	Environments []fileEnvironment `yaml:"environments"`
}

type fileEnvironment struct {
	Name             string   `yaml:"name"`
	Repository       string   `yaml:"repository"`
	Branch           string   `yaml:"branch"`
	Path             string   `yaml:"path"`
	ImageName        string   `yaml:"image_name"`
	Namespace        string   `yaml:"namespace"`
	Deployment       string   `yaml:"deployment"`
	RequiresApproval bool     `yaml:"requires_approval"`
	Approvers        []string `yaml:"approvers"`
	ApprovalHours    int      `yaml:"approval_timeout_hours"`
}

var pipelineNameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ParsePipelineFile reads a PipelineFilePath document into platform
// pipeline definitions for repository (engine argo, provider github).
// Unknown keys are rejected so a typo can't silently drop a setting.
// Field-level rules (gitops target, image repository) are left to the
// pipeline validation every create and update goes through.
func ParsePipelineFile(repository string, data []byte) ([]*Pipeline, error) {
	var f pipelineFile
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("%s: %w", PipelineFilePath, err)
	}
	if f.Version != 1 {
		return nil, fmt.Errorf("%s: version must be 1", PipelineFilePath)
	}
	if len(f.Pipelines) == 0 {
		return nil, fmt.Errorf("%s: no pipelines listed", PipelineFilePath)
	}
	d := f.Defaults
	seen := map[string]bool{}
	var errs []error
	out := make([]*Pipeline, 0, len(f.Pipelines))
	for i, fp := range f.Pipelines {
		if !pipelineNameRe.MatchString(fp.Name) {
			errs = append(errs, fmt.Errorf("pipeline %d: name %q must be lowercase letters, digits and dashes", i+1, fp.Name))
			continue
		}
		if seen[fp.Name] {
			errs = append(errs, fmt.Errorf("pipeline %q is listed twice", fp.Name))
			continue
		}
		seen[fp.Name] = true
		if fp.Image == "" {
			errs = append(errs, fmt.Errorf("pipeline %q: image is required", fp.Name))
			continue
		}

		p := &Pipeline{
			Name:           fp.Name,
			Repository:     NormalizeRepository(repository),
			Provider:       ProviderGitHub,
			Engine:         EngineArgo,
			Branch:         first(fp.Branch, d.Branch, "main"),
			Paths:          fp.Paths,
			BuildContext:   fp.Context,
			DockerfilePath: first(fp.Dockerfile, "Dockerfile"),
			ImageRepo:      fp.Image,
			BuildArgs:      fp.Build.Args,
			TagSuffix:      fp.Build.TagSuffix,
			TriggerEvents:  []string{string(TriggerPush)},
			Branches:       []string{},
		}
		if p.Paths == nil {
			p.Paths = []string{}
		}
		if pickBool(fp.PR, d.PR, true) {
			p.TriggerEvents = append(p.TriggerEvents, string(TriggerPR))
		}
		if t := pickTest(fp.Test, d.Test); t != nil {
			p.TestImage, p.TestCommand = t.Image, t.Command
		}
		if s := pickScan(fp.Scan, d.Scan); s != nil {
			p.ScanSeverity = strings.ToUpper(strings.ReplaceAll(s.Severity, " ", ""))
			p.ScanIgnoreUnfixed = s.IgnoreUnfixed != nil && *s.IgnoreUnfixed
		}
		p.SignImage = pickBool(fp.Sign, d.Sign, false)

		for j, fe := range fp.Environments {
			p.Environments = append(p.Environments, PipelineEnvironment{
				Position:             j,
				Name:                 fe.Name,
				Target:               EnvironmentTargetGitops,
				GitopsRepository:     NormalizeRepository(first(fe.Repository, d.Gitops.Repository)),
				GitopsBranch:         first(fe.Branch, d.Gitops.Branch, "main"),
				GitopsPath:           fe.Path,
				ImageName:            first(fe.ImageName, fp.Image),
				Namespace:            fe.Namespace,
				Deployment:           fe.Deployment,
				RequiresApproval:     fe.RequiresApproval,
				ApproverUserIDs:      nonNil(fe.Approvers),
				ApprovalTimeoutHours: fe.ApprovalHours,
			})
		}
		out = append(out, p)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("%s: %w", PipelineFilePath, err)
	}
	return out, nil
}

func first(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func pickBool(own, def *bool, fallback bool) bool {
	if own != nil {
		return *own
	}
	if def != nil {
		return *def
	}
	return fallback
}

func pickTest(own, def *fileTest) *fileTest {
	if own != nil {
		return own
	}
	return def
}

func pickScan(own, def *fileScan) *fileScan {
	if own != nil {
		return own
	}
	return def
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
