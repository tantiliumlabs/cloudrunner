package models

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
)

// EnvSecretName is the Secret (and SealedSecret) holding an app's sealed
// variables, in the app's own namespace.
func EnvSecretName(appName string) string {
	return appName + "-env"
}

// SealedEnvVars returns the variables stored sealed.
func SealedEnvVars(vars []EnvVar) []EnvVar {
	var out []EnvVar
	for _, v := range vars {
		if v.Sealed != "" {
			out = append(out, v)
		}
	}
	return out
}

// EnvSecretRevision fingerprints the sealed values ("" when there are
// none). Sealing is randomised, so it changes whenever a secret is set
// again, even to the same value. It goes on the pod template, so a changed
// secret rolls the app, and on the Secret, so app-controller can tell the
// controller has unsealed the latest version before copying it.
func EnvSecretRevision(vars []EnvVar) string {
	sealed := SealedEnvVars(vars)
	if len(sealed) == 0 {
		return ""
	}
	sort.Slice(sealed, func(i, j int) bool { return sealed[i].Key < sealed[j].Key })
	h := sha256.New()
	for _, v := range sealed {
		h.Write([]byte(v.Key))
		h.Write([]byte{0})
		h.Write([]byte(v.Sealed))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}
