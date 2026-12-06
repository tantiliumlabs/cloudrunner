package scanner

import (
	"context"
	"fmt"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/core/ports"
)

type SecretsScanner struct {
	k8sClient ports.KubernetesClient
}

func NewSecretsScanner(k8sClient ports.KubernetesClient) *SecretsScanner {
	return &SecretsScanner{k8sClient: k8sClient}
}

func (s *SecretsScanner) Scan(ctx context.Context) (*domain.SecretsReport, error) {
	report := &domain.SecretsReport{
		Timestamp:           time.Now().UTC(),
		UnmanagedSecrets:    []domain.SecretDetail{},
		StaleSecrets:        []domain.SecretDetail{},
		SecretsExpiringSoon: []domain.SecretDetail{},
	}

	namespaces, err := s.k8sClient.GetNamespaces(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get namespaces: %w", err)
	}

	totalAge := 0
	secretCount := 0

	for _, ns := range namespaces.Items {
		secrets, err := s.k8sClient.GetSecrets(ctx, ns.Name)
		if err != nil {
			continue
		}

		for _, secret := range secrets.Items {
			secretAge := time.Since(secret.CreationTimestamp.Time)
			ageDays := int(secretAge.Hours() / 24)

			secretCount++
			totalAge += ageDays

			isManaged := false
			if _, ok := secret.Annotations["cert-manager.io/certificate-name"]; ok {
				isManaged = true
			}
			if _, ok := secret.Annotations["external-secrets.io/secret-key"]; ok {
				isManaged = true
			}

			secretDetail := domain.SecretDetail{
				Name:        secret.Name,
				Namespace:   secret.Namespace,
				CreatedAt:   secret.CreationTimestamp.Time,
				LastRotated: secret.CreationTimestamp.Time,
				AgeDays:     ageDays,
				IsManaged:   isManaged,
				IsUsed:      true,
			}

			if !isManaged {
				report.UnmanagedSecrets = append(report.UnmanagedSecrets, secretDetail)
			}

			if ageDays > 90 {
				report.StaleSecrets = append(report.StaleSecrets, secretDetail)
			}

			if expiryStr, ok := secret.Annotations["expiry-date"]; ok {
				if expiry, err := time.Parse(time.RFC3339, expiryStr); err == nil {
					if time.Until(expiry) < 30*24*time.Hour {
						report.SecretsExpiringSoon = append(report.SecretsExpiringSoon, secretDetail)
					}
				}
			}
		}
	}

	if secretCount > 0 {
		report.AverageRotationAgeDays = float64(totalAge) / float64(secretCount)
	}

	return report, nil
}
