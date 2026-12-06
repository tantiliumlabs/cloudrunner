package services

import (
	"context"
	"fmt"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	pkgerrors "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/pkg/errors"
)

// WithSecretSealer turns on sealed secret variables (SECRET_ENV_VARS=sealed):
// from then on a variable marked secret is stored only sealed, and the app
// reads it from a Secret instead of its manifest.
func (s *AppService) WithSecretSealer(sealer ports.SecretSealer) *AppService {
	s.sealer = sealer
	return s
}

// prepareEnvVars runs before an app's configuration is saved. For each
// secret variable:
//   - a new value is sealed and the plain value dropped (sealer on);
//   - an empty value means "unchanged": the variable keeps what it had
//     before (sealed, or -- sealing on, stored plainly by an older
//     version -- sealed now). This is what a client sends back after
//     reading a sealed variable, and what a rollback rebuilt from the
//     Deployment's history has for a variable read from a Secret.
//
// Plain variables drop any sealed value. With the sealer off, new values
// stay plain exactly as before; already-sealed ones are still kept.
func (s *AppService) prepareEnvVars(ctx context.Context, app *models.App, previous []models.EnvVar) error {
	vars := app.Configuration.EnvVars
	if len(vars) == 0 {
		return nil
	}
	prev := make(map[string]models.EnvVar, len(previous))
	for _, v := range previous {
		prev[v.Key] = v
	}
	seal := func(value string) (string, error) {
		if app.Namespace == "" {
			return "", pkgerrors.NewValidationError("app has no namespace to keep its secrets in")
		}
		sealed, err := s.sealer.Seal(ctx, app.Namespace, models.EnvSecretName(app.Name), []byte(value))
		if err != nil {
			return "", fmt.Errorf("seal secret variable: %w", err)
		}
		return sealed, nil
	}

	out := make([]models.EnvVar, len(vars))
	for i, v := range vars {
		if !v.IsSecret {
			v.Sealed = ""
			out[i] = v
			continue
		}
		if v.Value == "" {
			old, ok := prev[v.Key]
			switch {
			case ok && old.Sealed != "":
				v.Sealed = old.Sealed
			case ok && old.Value != "" && s.sealer != nil:
				sealed, err := seal(old.Value)
				if err != nil {
					return err
				}
				v.Sealed = sealed
			case ok && old.Value != "":
				v.Value = old.Value
			default:
				// A secret that never had a value sealed stays as given;
				// a client-supplied Sealed is never trusted.
				v.Sealed = ""
			}
			out[i] = v
			continue
		}
		if s.sealer == nil {
			v.Sealed = ""
			out[i] = v
			continue
		}
		sealed, err := seal(v.Value)
		if err != nil {
			return err
		}
		v.Value, v.Sealed = "", sealed
		out[i] = v
	}
	app.Configuration.EnvVars = out
	return nil
}
