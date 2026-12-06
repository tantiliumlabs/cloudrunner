package ports

import "context"

// SecretSealer encrypts a value so that only the cluster's Sealed Secrets
// controller can decrypt it, and only into the Secret name in namespace
// (strict scope).
type SecretSealer interface {
	Seal(ctx context.Context, namespace, name string, value []byte) (string, error)
}
