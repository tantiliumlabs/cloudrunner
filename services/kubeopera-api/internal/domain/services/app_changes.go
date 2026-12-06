package services

import (
	"reflect"
	"sort"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

// appChanges names what an update changed, for the audit trail. It holds
// setting and variable names only, never values: the feed is shown to
// tenants and secret values must stay out of it.
type appChanges struct {
	fields  []string
	envVars []string
}

func describeAppChanges(before, after *models.App) appChanges {
	var c appChanges
	if before == nil || after == nil {
		return c
	}
	if before.Image != after.Image || before.Version != after.Version {
		c.fields = append(c.fields, "image")
	}
	b, a := before.Configuration, after.Configuration
	for _, f := range []struct {
		name    string
		changed bool
	}{
		{"port", b.Port != a.Port || b.Protocol != a.Protocol},
		{"domain", b.Domain != a.Domain || b.TLS != a.TLS || b.TLSIssuer != a.TLSIssuer},
		{"resources", !reflect.DeepEqual(b.Resources, a.Resources)},
		{"autoscaling", !reflect.DeepEqual(b.Autoscaling, a.Autoscaling)},
		{"health_checks", !reflect.DeepEqual(b.HealthChecks, a.HealthChecks)},
		{"release_strategy", !reflect.DeepEqual(before.DeploymentStrategy, after.DeploymentStrategy)},
		{"workload", !reflect.DeepEqual(before.Workload, after.Workload)},
	} {
		if f.changed {
			c.fields = append(c.fields, f.name)
		}
	}
	if c.envVars = changedEnvVarNames(b.EnvVars, a.EnvVars); len(c.envVars) > 0 {
		c.fields = append(c.fields, "env_vars")
	}
	return c
}

func changedEnvVarNames(before, after []models.EnvVar) []string {
	old := make(map[string]models.EnvVar, len(before))
	for _, v := range before {
		old[v.Key] = v
	}
	names := []string{}
	for _, v := range after {
		if prev, ok := old[v.Key]; !ok || prev != v {
			names = append(names, v.Key)
		}
		delete(old, v.Key)
	}
	for key := range old {
		names = append(names, key)
	}
	sort.Strings(names)
	return names
}

// addTo returns detail with the change names added; detail itself isn't
// modified, since it may belong to the request's context.
func (c appChanges) addTo(detail map[string]any) map[string]any {
	if len(c.fields) == 0 {
		return detail
	}
	out := make(map[string]any, len(detail)+2)
	for k, v := range detail {
		out[k] = v
	}
	out["changed"] = c.fields
	if len(c.envVars) > 0 {
		out["changed_env_vars"] = c.envVars
	}
	return out
}
