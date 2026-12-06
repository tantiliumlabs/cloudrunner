package kubernetes

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

var sealedSecretGVR = schema.GroupVersionResource{
	Group:    "bitnami.com",
	Version:  "v1alpha1",
	Resource: "sealedsecrets",
}

// envSecretRevisionAnnotation carries models.EnvSecretRevision on the
// unsealed Secret and the pod template. app-controller copies the Secret
// into the vCluster only once its revision matches the CR's, so it never
// ships a value the controller hasn't finished unsealing.
const envSecretRevisionAnnotation = "kubeopera.io/env-secret-revision"

// syncEnvSealedSecret makes the app's SealedSecret hold exactly its sealed
// variables, or removes it when there are none. The SealedSecret lives on
// the host next to the app's CR, which owns it: deleting the app's CR
// removes it, and the Sealed Secrets controller removes the Secret it
// produced in turn. owner is the CR (it must already exist).
func (c *CRClient) syncEnvSealedSecret(ctx context.Context, ns string, app *models.App, owner *unstructured.Unstructured) error {
	name := models.EnvSecretName(app.Name)
	sealed := models.SealedEnvVars(app.Configuration.EnvVars)
	client := c.dynamic.Resource(sealedSecretGVR).Namespace(ns)

	existing, err := client.Get(ctx, name, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("get SealedSecret %s/%s: %w", ns, name, err)
	}
	found := err == nil

	if len(sealed) == 0 {
		if !found {
			return nil
		}
		if err := client.Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete SealedSecret %s/%s: %w", ns, name, err)
		}
		return nil
	}

	encrypted := make(map[string]interface{}, len(sealed))
	for _, v := range sealed {
		encrypted[v.Key] = v.Sealed
	}
	obj := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "bitnami.com/v1alpha1",
			"kind":       "SealedSecret",
			"metadata": map[string]interface{}{
				"name":      name,
				"namespace": ns,
				"labels": map[string]interface{}{
					"app.kubernetes.io/managed-by": "kubeopera",
					"kubeopera.io/app-id":          app.ID,
				},
				"ownerReferences": []interface{}{
					map[string]interface{}{
						"apiVersion":         "kubeopera.io/v1alpha1",
						"kind":               "KubeOperaApp",
						"name":               owner.GetName(),
						"uid":                string(owner.GetUID()),
						"blockOwnerDeletion": false,
					},
				},
			},
			"spec": map[string]interface{}{
				"encryptedData": encrypted,
				"template": map[string]interface{}{
					"type": "Opaque",
					"metadata": map[string]interface{}{
						"name":      name,
						"namespace": ns,
						"labels": map[string]interface{}{
							"app.kubernetes.io/managed-by": "kubeopera",
						},
						"annotations": map[string]interface{}{
							envSecretRevisionAnnotation: models.EnvSecretRevision(app.Configuration.EnvVars),
						},
					},
				},
			},
		},
	}

	if !found {
		if _, err := client.Create(ctx, obj, metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("create SealedSecret %s/%s: %w", ns, name, err)
		}
		return nil
	}
	obj.SetResourceVersion(existing.GetResourceVersion())
	if _, err := client.Update(ctx, obj, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update SealedSecret %s/%s: %w", ns, name, err)
	}
	return nil
}
