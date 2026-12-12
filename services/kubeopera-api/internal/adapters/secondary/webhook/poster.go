// Package webhook sends alerts to addresses that tenants choose. The platform
// calls them from inside the cluster, so every connection is checked: only
// public addresses, only HTTPS, and no redirects.
package webhook

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"syscall"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// blocked is what net/netip's own checks let through but isn't the public
// internet: shared and test ranges, and IPv6 ranges that embed an IPv4
// address, which would otherwise hide a private one.
var blocked = func() []netip.Prefix {
	var out []netip.Prefix
	for _, p := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24",
		"203.0.113.0/24", "240.0.0.0/4", "::/96", "64:ff9b::/96", "64:ff9b:1::/48", "2001::/32", "2001:db8::/32",
		"2002::/16", "fec0::/10",
	} {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}()

func public(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}
	for _, p := range blocked {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}

// Poster implements ports.WebhookPoster.
type Poster struct {
	client *http.Client
}

func NewPoster() *Poster { return newPoster(public, nil) }

func newPoster(allowed func(netip.Addr) bool, transport func(*http.Transport)) *Poster {
	dialer := &net.Dialer{
		Timeout: 5 * time.Second,
		// Runs on the address actually being connected to, after DNS, so a
		// name can't pass a check and then resolve somewhere else.
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !allowed(ap.Addr()) {
				return ports.ErrWebhookAddress
			}
			return nil
		},
	}
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 8 * time.Second,
		DisableKeepAlives:     true,
	}
	if transport != nil {
		transport(tr)
	}
	return &Poster{client: &http.Client{
		Timeout:       10 * time.Second,
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// CheckURL reports whether an address is one Post might call.
func (p *Poster) CheckURL(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || len(rawURL) > 2048 {
		return ports.ErrWebhookAddress
	}
	if port := u.Port(); port != "" && port != "443" && port != "8443" {
		return ports.ErrWebhookAddress
	}
	// Names are checked when they're connected to.
	if addr, err := netip.ParseAddr(u.Hostname()); err == nil && !public(addr) {
		return ports.ErrWebhookAddress
	}
	return nil
}

// Post sends body. Its errors are shown to the tenant, so they say nothing
// about what answered beyond the status.
func (p *Poster) Post(ctx context.Context, rawURL string, headers map[string]string, body []byte) error {
	if err := p.CheckURL(rawURL); err != nil {
		return err
	}
	return p.post(ctx, rawURL, headers, body)
}

func (p *Poster) post(ctx context.Context, rawURL string, headers map[string]string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return ports.ErrWebhookAddress
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Tantilium-Alerts/1")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := p.client.Do(req)
	switch {
	case errors.Is(err, ports.ErrWebhookAddress):
		return ports.ErrWebhookAddress
	case err != nil:
		return errors.New("couldn't connect to the address")
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("the address answered with status %d", resp.StatusCode)
	}
	return nil
}
