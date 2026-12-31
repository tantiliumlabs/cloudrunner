package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
)

// SyncResult says what a pipelines.yaml sync changed.
type SyncResult struct {
	Created []string
	Updated []string
	// Unlisted are platform pipelines of the repository the file no longer
	// lists. They are left in place (their run history stays) and reported.
	Unlisted []string
}

// SyncPlatformFile reads domain.PipelineFilePath from repository at ref
// through the platform GitHub App and applies it. found=false means the
// repository has no such file (nothing changed).
func (s *PipelineService) SyncPlatformFile(ctx context.Context, repository, ref string) (res *SyncResult, found bool, err error) {
	if s.gitHost == nil {
		return nil, false, errors.New("platform GitHub App is not configured")
	}
	data, found, err := s.gitHost.GetFile(ctx, repository, domain.PipelineFilePath, ref)
	if err != nil || !found {
		return nil, found, err
	}
	defs, err := domain.ParsePipelineFile(repository, data)
	if err != nil {
		return nil, true, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	res, err = s.SyncPlatformPipelines(ctx, repository, defs)
	return res, true, err
}

// SyncPlatformPipelines makes the platform pipelines of repository match
// defs, matched by name: missing ones are created, listed ones updated.
// Every definition is validated before anything is written, so a bad file
// changes nothing.
func (s *PipelineService) SyncPlatformPipelines(ctx context.Context, repository string, defs []*domain.Pipeline) (*SyncResult, error) {
	repository = domain.NormalizeRepository(repository)
	for _, d := range defs {
		d.TenantID = domain.PlatformTenantID
		d.Repository = repository
		for i := range d.Environments {
			e := &d.Environments[i]
			if e.Target == domain.EnvironmentTargetGitops && e.GitopsRepository == "" {
				e.GitopsRepository = s.defaultGitopsRepository
			}
		}
		if err := validateArgoPipeline(d); err != nil {
			return nil, fmt.Errorf("pipeline %q: %w", d.Name, err)
		}
	}

	all, err := s.repo.ListPipelinesByRepository(ctx, repository)
	if err != nil {
		return nil, fmt.Errorf("list pipelines for %s: %w", repository, err)
	}
	existing := map[string]*domain.Pipeline{}
	for _, p := range all {
		if p.TenantID == domain.PlatformTenantID {
			existing[p.Name] = p
		}
	}

	res := &SyncResult{}
	listed := map[string]bool{}
	var errs []error
	for _, d := range defs {
		listed[d.Name] = true
		cur, ok := existing[d.Name]
		if !ok {
			if _, err := s.CreatePlatformPipeline(ctx, d); err != nil {
				errs = append(errs, fmt.Errorf("create %q: %w", d.Name, err))
				continue
			}
			res.Created = append(res.Created, d.Name)
			continue
		}
		branch, provider := d.Branch, d.Provider
		_, err := s.UpdatePipeline(ctx, domain.PlatformTenantID, cur.ID, PipelineChanges{
			Branch:            &branch,
			Provider:          &provider,
			Branches:          &d.Branches,
			Paths:             &d.Paths,
			TriggerEvents:     &d.TriggerEvents,
			DockerfilePath:    &d.DockerfilePath,
			BuildContext:      &d.BuildContext,
			TestImage:         &d.TestImage,
			TestCommand:       &d.TestCommand,
			ScanSeverity:      &d.ScanSeverity,
			ScanIgnoreUnfixed: &d.ScanIgnoreUnfixed,
			SignImage:         &d.SignImage,
			ImageRepo:         &d.ImageRepo,
			BuildArgs:         &d.BuildArgs,
			TagSuffix:         &d.TagSuffix,
			Environments:      &d.Environments,
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("update %q: %w", d.Name, err))
			continue
		}
		res.Updated = append(res.Updated, d.Name)
	}
	for name := range existing {
		if !listed[name] {
			res.Unlisted = append(res.Unlisted, name)
		}
	}
	slog.Info("platform pipelines synced", "repository", repository,
		"created", res.Created, "updated", res.Updated, "unlisted", res.Unlisted)
	return res, errors.Join(errs...)
}
