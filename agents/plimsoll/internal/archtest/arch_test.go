// Package archtest holds the rules Plimsoll's design depends on, checked on
// every build.
package archtest

import (
	"os/exec"
	"strings"
	"testing"
)

const module = "github.com/tantiliumlabs/cloudrunner/agents/plimsoll"

func deps(t *testing.T, pkgs ...string) []string {
	t.Helper()
	args := append([]string{"list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}"}, pkgs...)
	cmd := exec.Command("go", args...)
	cmd.Dir = "../.."
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	return strings.Fields(string(out))
}

// Plimsoll is the brain; nodes-manager is the hands. Plimsoll never talks
// to a cloud or to another cluster itself, so it carries no cloud SDK and
// can't load a kubeconfig.
func TestNoCloudSDKsAndNoKubeconfigs(t *testing.T) {
	forbidden := []string{"github.com/aws/", "github.com/Azure/", "cloud.google.com/", "google.golang.org/api/"}
	// The kubeconfig loader. Its api subpackage is only types, which
	// client-go's REST client always brings along.
	const loader = "k8s.io/client-go/tools/clientcmd"
	for _, d := range deps(t, "./...") {
		for _, f := range forbidden {
			if strings.HasPrefix(d, f) {
				t.Errorf("Plimsoll depends on %s; clouds are reached through nodes-manager only", d)
			}
		}
		if d == loader {
			t.Errorf("Plimsoll can load kubeconfigs (%s); clusters are reached through nodes-manager only", d)
		}
	}
}

// The core stays free of infrastructure: domain, ports and the forecasters
// use the standard library only, and the application layer never imports
// an adapter.
func TestCoreHasNoInfrastructure(t *testing.T) {
	for _, pkg := range []string{"./internal/domain", "./internal/ports", "./internal/forecast"} {
		for _, d := range deps(t, pkg) {
			if !strings.HasPrefix(d, module+"/internal/domain") && !strings.HasPrefix(d, module+"/internal/forecast") &&
				!strings.HasPrefix(d, module+"/internal/ports") {
				t.Errorf("%s depends on %s", pkg, d)
			}
		}
	}
	for _, d := range deps(t, "./internal/application") {
		if strings.HasPrefix(d, module+"/internal/adapters") {
			t.Errorf("the application layer imports an adapter: %s", d)
		}
	}
}
