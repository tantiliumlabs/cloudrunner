package github

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

func testKey(t *testing.T) (*rsa.PrivateKey, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return key, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
}

// fakeGitHub answers the endpoints the client uses and checks it is
// called the way GitHub requires.
func fakeGitHub(t *testing.T, key *rsa.PrivateKey) (*httptest.Server, *int32, *[]map[string]interface{}) {
	t.Helper()
	var mints int32
	var mintBodies []map[string]interface{}
	mux := http.NewServeMux()

	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		raw := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		tok, err := jwt.Parse(raw, func(*jwt.Token) (interface{}, error) { return &key.PublicKey, nil },
			jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer("123"))
		if err != nil || !tok.Valid {
			t.Errorf("app JWT not valid: %v", err)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.PathValue("id") == "404" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mintBodies = append(mintBodies, body)
		if repos, _ := body["repositories"].([]interface{}); len(repos) == 1 && repos[0] == "not-shared" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"message":"There is at least one repository that does not exist or is not accessible"}`))
			return
		}
		atomic.AddInt32(&mints, 1)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"token": "ghs_inst", "expires_at": time.Now().Add(time.Hour)})
	})

	mux.HandleFunc("GET /installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "token ghs_inst" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"repositories":[{"full_name":"acme/web","private":true,"default_branch":"main"}]}`))
	})

	mux.HandleFunc("POST /login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("client_id") != "Iv1.client" || r.Form.Get("client_secret") != "shh" {
			t.Errorf("client credentials not sent: %v", r.Form)
		}
		if r.Form.Get("code") != "good" {
			_, _ = w.Write([]byte(`{"error":"bad_verification_code"}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"ghu_user"}`))
	})

	mux.HandleFunc("GET /user/installations", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghu_user" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"installations":[{"id":42,"account":{"login":"acme","type":"Organization"}}]}`))
	})

	mux.HandleFunc("GET /repos/acme/web/contents/{path...}", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("ref") != "feature/x" {
			t.Errorf("ref not passed: %s", r.URL.RawQuery)
		}
		if r.PathValue("path") == "" {
			_, _ = w.Write([]byte(`[{"name":"Dockerfile","type":"file"},{"name":"src","type":"dir"}]`))
			return
		}
		if r.Header.Get("Accept") != "application/vnd.github.raw" {
			t.Errorf("raw content not requested")
		}
		_, _ = w.Write([]byte("FROM scratch\n"))
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &mints, &mintBodies
}

func newTestClient(t *testing.T) (*Client, *int32, *[]map[string]interface{}) {
	key, keyPEM := testKey(t)
	srv, mints, bodies := fakeGitHub(t, key)
	c, err := New(Config{AppID: "123", Slug: "tantilium-dev", PrivateKey: keyPEM, ClientID: "Iv1.client", ClientSecret: "shh", APIURL: srv.URL, WebURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return c, mints, bodies
}

func TestInstallURLCarriesState(t *testing.T) {
	c, _, _ := newTestClient(t)
	got := c.InstallURL("a.b+c")
	if !strings.HasSuffix(got, "/apps/tantilium-dev/installations/new?state=a.b%2Bc") {
		t.Fatalf("install url %s", got)
	}
}

func TestUserInstallations(t *testing.T) {
	c, _, _ := newTestClient(t)
	accts, err := c.UserInstallations(context.Background(), "good")
	if err != nil || len(accts) != 1 || accts[0].InstallationID != 42 || accts[0].Login != "acme" {
		t.Fatalf("accounts %+v err %v", accts, err)
	}
	if _, err := c.UserInstallations(context.Background(), "used"); err == nil || !strings.Contains(err.Error(), "bad_verification_code") {
		t.Fatalf("a refused code must fail, got %v", err)
	}
}

func TestInstallationTokenIsCached(t *testing.T) {
	c, mints, _ := newTestClient(t)
	for i := 0; i < 3; i++ {
		repos, err := c.Repositories(context.Background(), 42)
		if err != nil || len(repos) != 1 || repos[0].InstallationID != 42 || !repos[0].Private {
			t.Fatalf("repos %+v err %v", repos, err)
		}
	}
	if *mints != 1 {
		t.Fatalf("minted %d installation tokens, want 1", *mints)
	}
}

func TestRemovedInstallationIsNotFound(t *testing.T) {
	c, _, _ := newTestClient(t)
	if _, err := c.Repositories(context.Background(), 404); !errors.Is(err, ports.ErrGitHubNotFound) {
		t.Fatalf("want ErrGitHubNotFound, got %v", err)
	}
}

func TestRepoTokenIsScopedToOneRepoReadOnly(t *testing.T) {
	c, _, bodies := newTestClient(t)
	if _, err := c.RepoToken(context.Background(), 42, "acme/web"); err != nil {
		t.Fatal(err)
	}
	b := (*bodies)[0]
	repos, _ := b["repositories"].([]interface{})
	perms, _ := b["permissions"].(map[string]interface{})
	if len(repos) != 1 || repos[0] != "web" || len(perms) != 1 || perms["contents"] != "read" {
		t.Fatalf("token request %+v", b)
	}
	if _, err := c.RepoToken(context.Background(), 42, "acme/not-shared"); !errors.Is(err, ports.ErrGitHubNotFound) {
		t.Fatalf("unshared repo: want ErrGitHubNotFound, got %v", err)
	}
	if _, err := c.RepoToken(context.Background(), 42, "../etc"); err == nil {
		t.Fatal("malformed repository name accepted")
	}
}

func TestRootFilesAndContent(t *testing.T) {
	c, _, _ := newTestClient(t)
	files, err := c.RootFiles(context.Background(), 42, "acme/web", "feature/x")
	if err != nil || len(files) != 1 || files[0] != "Dockerfile" {
		t.Fatalf("files %v err %v", files, err)
	}
	b, err := c.FileContent(context.Background(), 42, "acme/web", "feature/x", "Dockerfile")
	if err != nil || string(b) != "FROM scratch\n" {
		t.Fatalf("content %q err %v", b, err)
	}
}
