package gcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

// The few GKE and Compute calls this adapter makes, over REST: Google's
// generated Compute client takes 1 GB of memory to compile for them.

const (
	gkeAPI     = "https://container.googleapis.com/v1/"
	computeAPI = "https://compute.googleapis.com/compute/v1/"
	scopeAll   = "https://www.googleapis.com/auth/cloud-platform"
	// maxBody bounds an answer; a project's whole cluster list is far less.
	maxBody = 32 << 20
)

type rest struct {
	http         *http.Client
	gke, compute string
}

// signIn uses Google's default credentials: a key or a workload identity
// file in GOOGLE_APPLICATION_CREDENTIALS, or the machine's own account.
func signIn(ctx context.Context) (*rest, error) {
	creds, err := google.FindDefaultCredentials(ctx, scopeAll)
	if err != nil {
		return nil, err
	}
	// The token source outlives the request that made it.
	c := oauth2.NewClient(context.WithoutCancel(ctx), creds.TokenSource)
	c.Timeout = 20 * time.Second
	return &rest{http: c, gke: gkeAPI, compute: computeAPI}, nil
}

type apiError struct {
	Error struct {
		Message string `json:"message"`
		Status  string `json:"status"`
		Errors  []struct {
			Reason string `json:"reason"`
		} `json:"errors"`
	} `json:"error"`
}

func (r *rest) call(ctx context.Context, method, url string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := r.http.Do(req)
	if err != nil {
		if _, ok := errorAs[*oauth2.RetrieveError](err); ok {
			return fmt.Errorf("%w: Google refused the sign-in: %v", port.ErrNotConfigured, err)
		}
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return statusError(resp.StatusCode, b)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("reading Google's answer: %w", err)
	}
	return nil
}

func statusError(code int, body []byte) error {
	var e apiError
	_ = json.Unmarshal(body, &e)
	msg := e.Error.Message
	if msg == "" {
		msg = http.StatusText(code)
	}
	var to error
	switch code {
	case http.StatusBadRequest:
		to = port.ErrInvalid
		// GKE's answer while another operation runs on the cluster.
		if e.Error.Status == "FAILED_PRECONDITION" {
			to = port.ErrConflict
		}
	case http.StatusUnauthorized:
		to = port.ErrNotConfigured
	case http.StatusForbidden:
		to = port.ErrForbidden
		for _, d := range e.Error.Errors {
			if strings.Contains(strings.ToLower(d.Reason), "ratelimit") || d.Reason == "quotaExceeded" {
				to = nil // asked too often, or too much: not a missing right
			}
		}
	case http.StatusNotFound:
		to = port.ErrNodeGroupNotFound
	case http.StatusConflict, http.StatusPreconditionFailed:
		to = port.ErrConflict
	}
	if to == nil {
		return fmt.Errorf("google answered %d: %s", code, msg)
	}
	return fmt.Errorf("%w: Google answered %d: %s", to, code, msg)
}
