package services

import (
	"context"
	"errors"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

// fakeSealer "seals" as sealed(<namespace>/<name>:<value>) so tests can see
// what was sealed for which Secret.
type fakeSealer struct {
	err   error
	calls int
}

func (f *fakeSealer) Seal(_ context.Context, ns, name string, value []byte) (string, error) {
	f.calls++
	if f.err != nil {
		return "", f.err
	}
	return "sealed(" + ns + "/" + name + ":" + string(value) + ")", nil
}

func envApp(vars ...models.EnvVar) *models.App {
	return &models.App{Name: "web", Namespace: "web", Configuration: models.Configuration{EnvVars: vars}}
}

func TestPrepareEnvVarsSealsNewSecrets(t *testing.T) {
	s := &AppService{sealer: &fakeSealer{}}
	app := envApp(
		models.EnvVar{Key: "API_KEY", Value: "s3cret", IsSecret: true},
		models.EnvVar{Key: "MODE", Value: "prod", Sealed: "client-supplied"},
	)
	if err := s.prepareEnvVars(context.Background(), app, nil); err != nil {
		t.Fatal(err)
	}
	got := app.Configuration.EnvVars
	if got[0].Value != "" || got[0].Sealed != "sealed(web/web-env:s3cret)" {
		t.Fatalf("secret not sealed for web/web-env: %+v", got[0])
	}
	if got[1].Value != "prod" || got[1].Sealed != "" {
		t.Fatalf("plain variable changed: %+v", got[1])
	}
}

func TestPrepareEnvVarsEmptyMeansUnchanged(t *testing.T) {
	sealer := &fakeSealer{}
	s := &AppService{sealer: sealer}
	previous := []models.EnvVar{
		{Key: "API_KEY", IsSecret: true, Sealed: "sealed(old)"},
		{Key: "LEGACY", Value: "plain-secret", IsSecret: true}, // stored before sealing existed
	}
	app := envApp(
		// What a client sends back after reading the app, or a rollback
		// rebuilt from a Deployment that reads them from the Secret.
		models.EnvVar{Key: "API_KEY", IsSecret: true, Sealed: "forged"},
		models.EnvVar{Key: "LEGACY", IsSecret: true},
		models.EnvVar{Key: "NEW_EMPTY", IsSecret: true, Sealed: "forged"},
	)
	if err := s.prepareEnvVars(context.Background(), app, previous); err != nil {
		t.Fatal(err)
	}
	got := app.Configuration.EnvVars
	if got[0].Sealed != "sealed(old)" {
		t.Fatalf("existing sealed value not kept: %+v", got[0])
	}
	if got[1].Value != "" || got[1].Sealed != "sealed(web/web-env:plain-secret)" {
		t.Fatalf("legacy plain secret not sealed on save: %+v", got[1])
	}
	if got[2].Sealed != "" {
		t.Fatalf("client-supplied sealed value trusted: %+v", got[2])
	}
}

func TestPrepareEnvVarsUntickingSecretDropsTheSealedValue(t *testing.T) {
	s := &AppService{sealer: &fakeSealer{}}
	app := envApp(models.EnvVar{Key: "API_KEY", Value: "now-plain", IsSecret: false, Sealed: "sealed(old)"})
	if err := s.prepareEnvVars(context.Background(), app, []models.EnvVar{{Key: "API_KEY", IsSecret: true, Sealed: "sealed(old)"}}); err != nil {
		t.Fatal(err)
	}
	if v := app.Configuration.EnvVars[0]; v.Value != "now-plain" || v.Sealed != "" {
		t.Fatalf("got %+v", v)
	}
}

func TestPrepareEnvVarsWithSealingOff(t *testing.T) {
	s := &AppService{}
	app := envApp(
		models.EnvVar{Key: "NEW", Value: "as-given", IsSecret: true},
		models.EnvVar{Key: "KEPT", IsSecret: true},
		models.EnvVar{Key: "LEGACY", IsSecret: true},
	)
	previous := []models.EnvVar{
		{Key: "KEPT", IsSecret: true, Sealed: "sealed(old)"},
		{Key: "LEGACY", Value: "plain-secret", IsSecret: true},
	}
	if err := s.prepareEnvVars(context.Background(), app, previous); err != nil {
		t.Fatal(err)
	}
	got := app.Configuration.EnvVars
	if got[0].Value != "as-given" || got[0].Sealed != "" {
		t.Fatalf("behaviour changed with sealing off: %+v", got[0])
	}
	if got[1].Sealed != "sealed(old)" {
		t.Fatalf("sealed value lost when sealing was turned off: %+v", got[1])
	}
	if got[2].Value != "plain-secret" {
		t.Fatalf("legacy value lost: %+v", got[2])
	}
}

func TestPrepareEnvVarsFailsRatherThanStoringPlainText(t *testing.T) {
	s := &AppService{sealer: &fakeSealer{err: errors.New("controller down")}}
	app := envApp(models.EnvVar{Key: "API_KEY", Value: "s3cret", IsSecret: true})
	if err := s.prepareEnvVars(context.Background(), app, nil); err == nil {
		t.Fatal("expected an error")
	}
	noNS := envApp(models.EnvVar{Key: "API_KEY", Value: "s3cret", IsSecret: true})
	noNS.Namespace = ""
	if err := (&AppService{sealer: &fakeSealer{}}).prepareEnvVars(context.Background(), noNS, nil); err == nil {
		t.Fatal("sealed without a namespace")
	}
}

func TestEnvSecretRevision(t *testing.T) {
	a := []models.EnvVar{{Key: "B", Sealed: "2"}, {Key: "A", Sealed: "1"}, {Key: "P", Value: "x"}}
	b := []models.EnvVar{{Key: "A", Sealed: "1"}, {Key: "B", Sealed: "2"}}
	if models.EnvSecretRevision(a) != models.EnvSecretRevision(b) || models.EnvSecretRevision(a) == "" {
		t.Fatal("revision should depend only on the sealed values, not their order")
	}
	if models.EnvSecretRevision([]models.EnvVar{{Key: "A", Sealed: "1"}, {Key: "B", Sealed: "3"}}) == models.EnvSecretRevision(b) {
		t.Fatal("revision unchanged after a secret changed")
	}
	if models.EnvSecretRevision([]models.EnvVar{{Key: "P", Value: "x"}}) != "" {
		t.Fatal("revision without sealed values")
	}
}
