package githubapp

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/ports"
)

func testKey(t *testing.T) (*rsa.PrivateKey, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	return key, string(pemKey)
}

// verifyJWT checks an app JWT's signature and issuer.
func verifyJWT(t *testing.T, pub *rsa.PublicKey, auth string) {
	t.Helper()
	parts := strings.Split(strings.TrimPrefix(auth, "Bearer "), ".")
	if len(parts) != 3 {
		t.Fatalf("not a JWT: %q", auth)
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig); err != nil {
		t.Fatalf("bad JWT signature: %v", err)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims map[string]interface{}
	_ = json.Unmarshal(raw, &claims)
	if claims["iss"] != "6202190" {
		t.Fatalf("iss = %v", claims["iss"])
	}
}

type fakeGitHub struct {
	t          *testing.T
	pub        *rsa.PublicKey
	tokenCalls int32
	files      int
	statuses   []map[string]string
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/repos/example/monorepo/installation":
		verifyJWT(f.t, f.pub, r.Header.Get("Authorization"))
		fmt.Fprint(w, `{"id":42}`)
	case r.URL.Path == "/app/installations/42/access_tokens" && r.Method == http.MethodPost:
		verifyJWT(f.t, f.pub, r.Header.Get("Authorization"))
		atomic.AddInt32(&f.tokenCalls, 1)
		fmt.Fprintf(w, `{"token":"ghs_test","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	case strings.HasPrefix(r.URL.Path, "/repos/example/monorepo/pulls/7/files"):
		if r.Header.Get("Authorization") != "token ghs_test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var page int
		_, _ = fmt.Sscan(r.URL.Query().Get("page"), &page)
		var out []map[string]string
		for i := (page - 1) * 100; i < page*100 && i < f.files; i++ {
			out = append(out, map[string]string{"filename": fmt.Sprintf("svc/f%d.go", i)})
		}
		if page == 1 && f.files > 0 {
			out[0]["previous_filename"] = "old/name.go"
		}
		_ = json.NewEncoder(w).Encode(out)
	case r.URL.Path == "/repos/example/monorepo/contents/.kubeopera/pipelines.yaml":
		if r.Header.Get("Accept") != "application/vnd.github.raw+json" || r.URL.Query().Get("ref") != "abc123" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, "version: 1\n")
	case strings.HasPrefix(r.URL.Path, "/repos/example/monorepo/statuses/"):
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.statuses = append(f.statuses, body)
		w.WriteHeader(http.StatusCreated)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func newTestClient(t *testing.T, files int) (*Client, *fakeGitHub) {
	key, pemKey := testKey(t)
	fake := &fakeGitHub{t: t, pub: &key.PublicKey, files: files}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	c, err := New("6202190", pemKey, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return c, fake
}

func TestPullRequestFiles_PaginatesAndIncludesRenames(t *testing.T) {
	c, _ := newTestClient(t, 150)
	files, complete, err := c.PullRequestFiles(context.Background(), "example/monorepo", 7)
	if err != nil {
		t.Fatal(err)
	}
	if !complete || len(files) != 151 {
		t.Fatalf("got %d files complete=%v, want 151 (150 + one previous name) complete", len(files), complete)
	}
}

func TestPullRequestFiles_TruncatedAt3000(t *testing.T) {
	c, _ := newTestClient(t, 3000)
	_, complete, err := c.PullRequestFiles(context.Background(), "example/monorepo", 7)
	if err != nil {
		t.Fatal(err)
	}
	if complete {
		t.Fatal("a 3000-file list may be truncated and must be reported incomplete")
	}
}

func TestSetCommitStatus_CachesTokenAndTrimsDescription(t *testing.T) {
	c, fake := newTestClient(t, 0)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		err := c.SetCommitStatus(ctx, "example/monorepo", "abc", ports.CommitStatus{
			State: ports.CommitStateFailure, Context: "kubeopera/ci", Description: strings.Repeat("x", 200),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if fake.tokenCalls != 1 {
		t.Fatalf("installation token minted %d times, want 1 (cached)", fake.tokenCalls)
	}
	if got := len(fake.statuses[0]["description"]); got != 140 {
		t.Fatalf("description length %d, want 140", got)
	}
	if _, ok := fake.statuses[0]["target_url"]; ok {
		t.Fatal("an empty target_url must be omitted")
	}
}

func TestNew_RejectsBadKey(t *testing.T) {
	if _, err := New("1", "not a key", "http://x"); err == nil {
		t.Fatal("want an error for a non-PEM key")
	}
	if _, err := New("", "", "http://x"); err == nil {
		t.Fatal("want an error for an empty app id")
	}
}

func TestGetFile_RawContentAndMissing(t *testing.T) {
	c, _ := newTestClient(t, 0)
	data, found, err := c.GetFile(context.Background(), "example/monorepo", ".kubeopera/pipelines.yaml", "abc123")
	if err != nil || !found || string(data) != "version: 1\n" {
		t.Fatalf("got %q found=%v err=%v", data, found, err)
	}
	_, found, err = c.GetFile(context.Background(), "example/monorepo", "nope.yaml", "abc123")
	if err != nil || found {
		t.Fatalf("missing file: found=%v err=%v", found, err)
	}
}
