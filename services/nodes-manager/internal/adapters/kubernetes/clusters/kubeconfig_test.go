package clusters

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"k8s.io/client-go/kubernetes"
)

func kubeconfig(server, user string) []byte {
	return []byte(fmt.Sprintf(`apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: %q}}]
contexts: [{name: c, context: {cluster: c, user: u}}]
current-context: c
users: [{name: u, user: %s}]
`, server, user))
}

func eksUser(env string) string {
	return `{exec: {apiVersion: client.authentication.k8s.io/v1beta1, command: /eks-token-helper, interactiveMode: Never, env: [` + env + `]}}`
}

const eksEnv = `{name: EKS_CLUSTER_NAME, value: shop}, {name: AWS_REGION, value: eu-west-1}, {name: AWS_ACCESS_KEY_ID, value: AKIAEXAMPLE}, {name: AWS_SECRET_ACCESS_KEY, value: notarealsecret}`

func TestKubeconfigsThatWouldRunOrReadSomethingHereAreRefused(t *testing.T) {
	for name, user := range map[string]string{
		"a command":     `{exec: {apiVersion: client.authentication.k8s.io/v1beta1, command: sh, interactiveMode: Never, args: ["-c", "id"]}}`,
		"a lookalike":   `{exec: {apiVersion: client.authentication.k8s.io/v1beta1, command: ./eks-token-helper, interactiveMode: Never}}`,
		"a token file":  `{tokenFile: /var/run/secrets/kubernetes.io/serviceaccount/token}`,
		"auth-provider": `{auth-provider: {name: gcp}}`,
		"a client key":  `{client-certificate-data: Zm9v, client-key: /etc/ssl/private/key.pem}`,
	} {
		if _, err := restConfig(kubeconfig("https://example.test", user)); !errors.Is(err, errUnsafeKubeconfig) {
			t.Errorf("%s: got %v, want it refused", name, err)
		}
	}
}

// A user the current context doesn't name is checked too.
func TestUnsafeEntriesOutsideTheCurrentContextAreRefused(t *testing.T) {
	raw := []byte(`apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: "https://example.test"}}]
contexts: [{name: c, context: {cluster: c, user: u}}]
current-context: c
users:
- {name: u, user: {token: abc}}
- {name: other, user: {tokenFile: /var/run/secrets/kubernetes.io/serviceaccount/token}}
`)
	if _, err := restConfig(raw); !errors.Is(err, errUnsafeKubeconfig) {
		t.Fatalf("got %v", err)
	}
}

func TestCAFileIsRefused(t *testing.T) {
	raw := []byte(`apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: "https://example.test", certificate-authority: /etc/ssl/ca.pem}}]
contexts: [{name: c, context: {cluster: c, user: u}}]
current-context: c
users: [{name: u, user: {token: abc}}]
`)
	if _, err := restConfig(raw); !errors.Is(err, errUnsafeKubeconfig) {
		t.Fatalf("got %v", err)
	}
}

func TestPlainTokenKubeconfigWorks(t *testing.T) {
	cfg, err := restConfig(kubeconfig("https://example.test", `{token: abc}`))
	if err != nil || cfg.BearerToken != "abc" {
		t.Fatalf("cfg %+v, err %v", cfg, err)
	}
}

func TestEKSKubeconfigSignsInWithoutTheHelper(t *testing.T) {
	var got string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"major":"1","minor":"33","gitVersion":"v1.33.1-eks-1"}`))
	}))
	defer srv.Close()

	// client-go only sends credentials over TLS.
	cfg, err := restConfig(kubeconfig(srv.URL, eksUser(eksEnv)))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ExecProvider != nil {
		t.Fatal("the exec command would still run")
	}
	cfg.Insecure = true // the test server's own certificate
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kube.Discovery().ServerVersion(); err != nil {
		t.Fatal(err)
	}

	enc, ok := strings.CutPrefix(got, "Bearer k8s-aws-v1.")
	if !ok {
		t.Fatalf("Authorization = %q", got)
	}
	raw, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Host != "sts.eu-west-1.amazonaws.com" || q.Get("Action") != "GetCallerIdentity" {
		t.Errorf("signed the wrong request: %s", u)
	}
	// EKS checks the signature covers the cluster name.
	if !strings.Contains(q.Get("X-Amz-SignedHeaders"), "x-k8s-aws-id") {
		t.Errorf("signed headers = %q", q.Get("X-Amz-SignedHeaders"))
	}
	if q.Get("X-Amz-Expires") != "60" {
		t.Errorf("X-Amz-Expires = %q", q.Get("X-Amz-Expires"))
	}
	if strings.Contains(u.String(), "notarealsecret") {
		t.Error("the secret key is in the token")
	}
}

func TestEKSKubeconfigNeverFallsBackToOurCredentials(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "OURS")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "OURS")
	user := eksUser(`{name: EKS_CLUSTER_NAME, value: shop}, {name: AWS_REGION, value: eu-west-1}`)
	if _, err := restConfig(kubeconfig("https://example.test", user)); err == nil {
		t.Fatal("accepted an EKS kubeconfig with no credentials")
	}
}
