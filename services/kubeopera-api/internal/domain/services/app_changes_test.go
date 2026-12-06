package services

import (
	"reflect"
	"strings"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

func TestDescribeAppChanges(t *testing.T) {
	before := &models.App{Image: "api", Version: "1", Configuration: models.Configuration{
		Port:    80,
		EnvVars: []models.EnvVar{{Key: "KEEP", Value: "a"}, {Key: "EDIT", Value: "old-secret-value", IsSecret: true}, {Key: "DROP", Value: "x"}},
	}}
	after := &models.App{Image: "api", Version: "2", Configuration: models.Configuration{
		Port:    8080,
		EnvVars: []models.EnvVar{{Key: "KEEP", Value: "a"}, {Key: "EDIT", Value: "new-secret-value", IsSecret: true}, {Key: "ADD", Value: "y"}},
	}}
	got := describeAppChanges(before, after)
	if want := []string{"image", "port", "env_vars"}; !reflect.DeepEqual(got.fields, want) {
		t.Fatalf("fields = %v, want %v", got.fields, want)
	}
	if want := []string{"ADD", "DROP", "EDIT"}; !reflect.DeepEqual(got.envVars, want) {
		t.Fatalf("envVars = %v, want %v", got.envVars, want)
	}

	context := map[string]any{"to_revision": 3}
	detail := got.addTo(context)
	if len(context) != 1 || detail["to_revision"] != 3 {
		t.Fatalf("detail wrong or the caller's map was changed: %v %v", detail, context)
	}
	for _, v := range detail {
		if strings.Contains(strings.Join(asStrings(v), " "), "secret-value") {
			t.Fatalf("a value reached the audit trail: %v", detail)
		}
	}
}

func asStrings(v any) []string {
	if s, ok := v.([]string); ok {
		return s
	}
	return nil
}

func TestNoChangesLeavesDetailAlone(t *testing.T) {
	app := &models.App{Image: "api", Version: "1"}
	if d := describeAppChanges(app, app).addTo(nil); d != nil {
		t.Fatalf("detail = %v", d)
	}
}
