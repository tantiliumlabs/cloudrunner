package githubapp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/ports"
)

func newTest(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	c, _ := newTestMinted(t, h)
	return c
}

// newTestMinted is newTest that also counts the tokens minted; each is
// "ghs_<n>" and lasts an hour from the client's clock.
func newTestMinted(t *testing.T, h http.HandlerFunc) (*Client, *int) {
	t.Helper()
	minted := 0
	var c *Client
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/o/gitops/installation", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"id":9}`) })
	mux.HandleFunc("/app/installations/9/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		minted++
		fmt.Fprintf(w, `{"token":"ghs_%d","expires_at":%q}`, minted, c.now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("/repos/o/gitops/contents/", h)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	var err error
	c, err = New("6202190", string(pemKey), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return c, &minted
}

// A token is reused only while it has 40 minutes left, so a run that waits
// for a node still clones with a valid one.
func TestInstallationTokenFreshEnough(t *testing.T) {
	c, minted := newTestMinted(t, func(w http.ResponseWriter, r *http.Request) {})
	start := time.Now()
	c.now = func() time.Time { return start }
	ctx := context.Background()
	first, err := c.InstallationToken(ctx, "o/gitops")
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return start.Add(15 * time.Minute) }
	if tok, _ := c.InstallationToken(ctx, "o/gitops"); tok != first || *minted != 1 {
		t.Fatalf("45 minutes left: want the cached token, got %s after %d mints", tok, *minted)
	}
	c.now = func() time.Time { return start.Add(25 * time.Minute) }
	if tok, _ := c.InstallationToken(ctx, "o/gitops"); tok == first || *minted != 2 {
		t.Fatalf("35 minutes left: want a new token, got %s after %d mints", tok, *minted)
	}
}

func TestGetAndPutFile(t *testing.T) {
	var put map[string]string
	c := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "token ghs_1" {
			w.WriteHeader(401)
			return
		}
		if r.URL.Path != "/repos/o/gitops/contents/fluxcd/apps/x/overlays/development/kustomization.yaml" {
			w.WriteHeader(404)
			return
		}
		switch r.Method {
		case http.MethodGet:
			if r.URL.Query().Get("ref") != "main" {
				w.WriteHeader(400)
				return
			}
			enc := base64.StdEncoding.EncodeToString([]byte("images: []\n"))
			fmt.Fprintf(w, `{"sha":"blob1","encoding":"base64","content":%q}`, enc[:4]+"\n"+enc[4:])
		case http.MethodPut:
			_ = json.NewDecoder(r.Body).Decode(&put)
			if put["sha"] != "blob1" {
				w.WriteHeader(409)
				return
			}
			fmt.Fprint(w, `{"commit":{"sha":"c0ffee"}}`)
		}
	})
	ctx := context.Background()
	path := "fluxcd/apps/x/overlays/development/kustomization.yaml"
	content, sha, err := c.GetFile(ctx, "o/gitops", path, "main")
	if err != nil || content != "images: []\n" || sha != "blob1" {
		t.Fatalf("GetFile = %q %q %v", content, sha, err)
	}
	commit, err := c.PutFile(ctx, "o/gitops", path, "main", "new\n", "blob1", "msg")
	if err != nil || commit != "c0ffee" {
		t.Fatalf("PutFile = %q %v", commit, err)
	}
	if dec, _ := base64.StdEncoding.DecodeString(put["content"]); string(dec) != "new\n" || put["branch"] != "main" {
		t.Fatalf("put body %v", put)
	}
	_, err = c.PutFile(ctx, "o/gitops", path, "main", "new\n", "stale", "msg")
	if !errors.Is(err, ports.ErrGitConflict) {
		t.Fatalf("stale sha: want ErrGitConflict, got %v", err)
	}
	if !strings.Contains(contentsPath("o/r", "a b/c.yaml"), "a%20b/c.yaml") {
		t.Fatal("path segments must be escaped")
	}
}
