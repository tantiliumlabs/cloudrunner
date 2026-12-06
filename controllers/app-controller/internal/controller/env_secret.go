package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	v1alpha1 "github.com/tantiliumlabs/cloudrunner/controllers/app-controller/api/v1alpha1"
)

// envSecretRevisionAnnotation is set by kubeopera-api on the SealedSecret's
// template, so the unsealed Secret says which version of the values it holds.
const envSecretRevisionAnnotation = "kubeopera.io/env-secret-revision"

const managedByLabel = "app.kubernetes.io/managed-by"

// envSecretReady reports whether the host-cluster env Secret exists at the
// revision the spec expects. Not found or an older revision means the
// Sealed Secrets controller hasn't caught up yet (normally seconds).
func (r *KubeOperaAppReconciler) envSecretReady(ctx context.Context, app *v1alpha1.KubeOperaApp) (bool, error) {
	ref := app.Spec.EnvSecret
	if ref.SecretRef == "" {
		return true, nil
	}
	var s corev1.Secret
	err := r.Get(ctx, types.NamespacedName{Name: ref.SecretRef, Namespace: app.Namespace}, &s)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("get env secret %s/%s: %w", app.Namespace, ref.SecretRef, err)
	}
	return s.Annotations[envSecretRevisionAnnotation] == ref.Revision, nil
}

// ensureEnvSecret copies the host env Secret into the tenant vCluster's app
// namespace, like ensureRegistrySecret. With no secret variables it removes
// a copy this controller made earlier (the app's last secret was removed).
func (r *KubeOperaAppReconciler) ensureEnvSecret(ctx context.Context, targetClient client.Client, app *v1alpha1.KubeOperaApp, ns string) error {
	ref := app.Spec.EnvSecret
	if ref.SecretRef == "" {
		var old corev1.Secret
		err := targetClient.Get(ctx, types.NamespacedName{Name: app.Name + "-env", Namespace: ns}, &old)
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("get old env secret in tenant vCluster: %w", err)
		}
		// Only ever a copy we made, never a tenant's own Secret.
		if old.Labels[managedByLabel] != "kubeopera" || old.Annotations[envSecretRevisionAnnotation] == "" {
			return nil
		}
		if err := targetClient.Delete(ctx, &old); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete old env secret in tenant vCluster: %w", err)
		}
		return nil
	}

	var hostSecret corev1.Secret
	if err := r.Get(ctx, types.NamespacedName{Name: ref.SecretRef, Namespace: app.Namespace}, &hostSecret); err != nil {
		return fmt.Errorf("get env secret %s/%s: %w", app.Namespace, ref.SecretRef, err)
	}
	tenantSecret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: ref.SecretRef, Namespace: ns}}
	_, err := controllerutil.CreateOrUpdate(ctx, targetClient, tenantSecret, func() error {
		if tenantSecret.Labels == nil {
			tenantSecret.Labels = map[string]string{}
		}
		if tenantSecret.Annotations == nil {
			tenantSecret.Annotations = map[string]string{}
		}
		tenantSecret.Labels[managedByLabel] = "kubeopera"
		tenantSecret.Annotations[envSecretRevisionAnnotation] = hostSecret.Annotations[envSecretRevisionAnnotation]
		tenantSecret.Type = corev1.SecretTypeOpaque
		tenantSecret.Data = hostSecret.Data
		return nil
	})
	if err != nil {
		return fmt.Errorf("create/update env secret %s/%s in tenant vCluster: %w", ns, ref.SecretRef, err)
	}
	return nil
}
