package gitsource

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
)

func TestGitHub_LatestCommitAndFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/repos/acme/etl/commits":
			if r.URL.Query().Get("path") != "pipelines/orders.yaml" || r.URL.Query().Get("sha") != "main" {
				t.Errorf("query = %v", r.URL.Query())
			}
			_, _ = w.Write([]byte(`[{"sha":"abc1234def","commit":{"message":"tune partitions\n\nbody"}}]`))
		case "/repos/acme/etl/contents/pipelines/orders.yaml":
			if r.URL.Query().Get("ref") != "abc1234def" || r.Header.Get("Accept") != "application/vnd.github.raw" {
				t.Errorf("file request = %v %v", r.URL, r.Header)
			}
			_, _ = w.Write([]byte("kind: DataPipeline\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := New().WithBaseURLs(srv.URL, "")
	src := domain.GitSource{Provider: "github", Repository: "acme/etl", Branch: "main", Path: "pipelines/orders.yaml"}
	commit, err := c.LatestCommit(context.Background(), src, "tok")
	if err != nil || commit.SHA != "abc1234def" {
		t.Fatalf("commit = %+v, %v", commit, err)
	}
	raw, err := c.ReadFile(context.Background(), src, "tok", commit.SHA)
	if err != nil || string(raw) != "kind: DataPipeline\n" {
		t.Fatalf("file = %q, %v", raw, err)
	}
	if _, err := c.LatestCommit(context.Background(), src, "wrong"); err == nil {
		t.Fatal("a refused token must be an error")
	}
}

func TestGitLab_UsesProjectPathAndPrivateToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.EscapedPath() == "/projects/group%2Fsub%2Fetl/repository/commits" {
			_, _ = w.Write([]byte(`[{"id":"f00","message":"m"}]`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	c := New().WithBaseURLs("", srv.URL)
	commit, err := c.LatestCommit(context.Background(), domain.GitSource{Provider: "gitlab", Repository: "group/sub/etl", Branch: "main", Path: "p.yaml"}, "tok")
	if err != nil || commit.SHA != "f00" {
		t.Fatalf("commit = %+v, %v", commit, err)
	}
}
