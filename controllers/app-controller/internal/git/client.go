package git

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"github.com/go-git/go-git/v5/storage/memory"
	gossh "golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/tantiliumlabs/cloudrunner/controllers/app-controller/api/v1alpha1"

	"github.com/go-git/go-billy/v5/memfs"
)

type Client struct {
	k8sClient client.Client
}

func NewClient(k8sClient client.Client) *Client {
	return &Client{k8sClient: k8sClient}
}

func (c *Client) PushManifests(ctx context.Context, gitSpec v1alpha1.GitSpec, gitPath string, manifests map[string][]byte) error {
	auth, err := c.resolveAuth(ctx, gitSpec)
	if err != nil {
		return fmt.Errorf("resolve git auth: %w", err)
	}

	fs := memfs.New()
	store := memory.NewStorage()

	repo, err := gogit.Clone(store, fs, &gogit.CloneOptions{
		URL:           gitSpec.URL,
		Auth:          auth,
		Depth:         1,
		SingleBranch:  true,
		ReferenceName: plumbingBranch(gitSpec.Branch),
	})
	if err != nil {
		return fmt.Errorf("git clone: %w", err)
	}

	wt, err := repo.Worktree()
	if err != nil {
		return fmt.Errorf("worktree: %w", err)
	}

	if err := fs.MkdirAll(gitPath, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", gitPath, err)
	}

	for name, data := range manifests {
		fullPath := filepath.Join(gitPath, name)
		f, err := fs.Create(fullPath)
		if err != nil {
			return fmt.Errorf("create %s: %w", fullPath, err)
		}
		if _, err := f.Write(data); err != nil {
			_ = f.Close()
			return fmt.Errorf("write %s: %w", fullPath, err)
		}
		_ = f.Close()
	}

	if _, err := wt.Add("."); err != nil {
		return fmt.Errorf("git add: %w", err)
	}

	status, err := wt.Status()
	if err != nil {
		return fmt.Errorf("git status: %w", err)
	}
	if status.IsClean() {
		return nil // nothing changed
	}

	_, err = wt.Commit(fmt.Sprintf("kubeopera: sync manifests for %s", gitPath), &gogit.CommitOptions{
		Author: &object.Signature{
			Name:  envOr("GIT_AUTHOR_NAME", "KubeOpera Controller"),
			Email: envOr("GIT_AUTHOR_EMAIL", "controller@kubeopera.local"),
			When:  time.Now(),
		},
	})
	if err != nil {
		return fmt.Errorf("git commit: %w", err)
	}

	if err := repo.Push(&gogit.PushOptions{Auth: auth}); err != nil && err != gogit.NoErrAlreadyUpToDate {
		return fmt.Errorf("git push: %w", err)
	}

	return nil
}

func (c *Client) resolveAuth(ctx context.Context, gitSpec v1alpha1.GitSpec) (transport.AuthMethod, error) {
	ns := gitSpec.Namespace
	if ns == "" {
		ns = "default"
	}

	var secret corev1.Secret
	if err := c.k8sClient.Get(ctx, types.NamespacedName{Name: gitSpec.SecretRef, Namespace: ns}, &secret); err != nil {
		return nil, fmt.Errorf("get secret %s/%s: %w", ns, gitSpec.SecretRef, err)
	}

	if pk, ok := secret.Data["ssh-privatekey"]; ok {
		signer, err := ssh.NewPublicKeys("git", pk, "")
		if err != nil {
			return nil, fmt.Errorf("parse ssh key: %w", err)
		}
		callback, err := githubHostKeyCallback()
		if err != nil {
			return nil, fmt.Errorf("build known_hosts callback: %w", err)
		}
		signer.HostKeyCallback = callback
		return signer, nil
	}

	if password, ok := secret.Data["password"]; ok {
		username := "git"
		if u, ok := secret.Data["username"]; ok {
			username = string(u)
		}
		return &githttp.BasicAuth{Username: username, Password: string(password)}, nil
	}

	return nil, fmt.Errorf("secret %s/%s must contain ssh-privatekey or password", ns, gitSpec.SecretRef)
}

// githubHostKeyCallback builds a HostKeyCallback that verifies against
// github.com's pinned host keys, written to a throwaway temp file since
// go-git's NewKnownHostsCallback (and the underlying knownhosts.New) only
// accepts file paths -- there is no known_hosts file to fall back to
// inside this container ($HOME/.ssh doesn't exist), which is what
// go-git's own zero-arg default previously failed on.
func githubHostKeyCallback() (gossh.HostKeyCallback, error) {
	f, err := os.CreateTemp("", "known_hosts")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())

	if _, err := f.WriteString(githubKnownHosts); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}

	return ssh.NewKnownHostsCallback(f.Name())
}

func plumbingBranch(branch string) plumbing.ReferenceName {
	if branch == "" {
		branch = "main"
	}
	return plumbing.NewBranchReferenceName(branch)
}

// envOr returns the environment variable key, or def when it is unset.
func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
