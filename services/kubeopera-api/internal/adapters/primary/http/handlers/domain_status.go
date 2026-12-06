package handlers

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/render"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

// DomainDNS is what public DNS says about an app's address.
type DomainDNS struct {
	// Found is true when the name resolves to where the app is served:
	// any address for a platform name, the platform name's addresses for
	// a custom one.
	Found bool `json:"found"`
	// ExpectedCNAME is the record a custom domain should point at; empty
	// for platform names, whose DNS is managed for the tenant.
	ExpectedCNAME string    `json:"expected_cname,omitempty"`
	CNAME         string    `json:"cname,omitempty"`
	Addresses     []string  `json:"addresses"`
	Message       string    `json:"message"`
	CheckedAt     time.Time `json:"checked_at"`
}

// DomainCertificate is the certificate the app's address serves.
type DomainCertificate struct {
	// Ready is true when a normal client trusts it for this name.
	Ready    bool       `json:"ready"`
	Issuer   string     `json:"issuer,omitempty"`
	NotAfter *time.Time `json:"not_after,omitempty"`
	Message  string     `json:"message"`
}

type DomainStatus struct {
	Host        string            `json:"host"`
	Managed     bool              `json:"managed"`
	DNS         DomainDNS         `json:"dns"`
	Certificate DomainCertificate `json:"certificate"`
}

// Lookups go to public DNS (externalDNSResolver), so the answer is what the
// app's visitors see. Vars so tests can stand in.
var (
	domainLookupHost = func(ctx context.Context, host string) ([]string, error) {
		return externalDNSResolver.LookupHost(ctx, host)
	}
	domainLookupCNAME = func(ctx context.Context, host string) (string, error) {
		return externalDNSResolver.LookupCNAME(ctx, host)
	}
	domainPeerCertificate = func(ctx context.Context, addr, host string) (*x509.Certificate, error) {
		d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 3 * time.Second}, Config: &tls.Config{ServerName: host}}
		conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(addr, "443"))
		if err != nil {
			return nil, err
		}
		defer func() { _ = conn.Close() }()
		certs := conn.(*tls.Conn).ConnectionState().PeerCertificates
		if len(certs) == 0 {
			return nil, errors.New("no certificate served")
		}
		return certs[0], nil
	}
)

// GetDomainStatus (GET /apps/{appId}/domain/status) says whether the app's
// address resolves and serves a trusted certificate, and if not, why.
func (h *AppHandler) GetDomainStatus(w http.ResponseWriter, r *http.Request) {
	app, err := h.appService.GetApp(r.Context(), chi.URLParam(r, "appId"), middleware.GetTenantID(r.Context()))
	if err != nil {
		h.handleError(w, r, err, "App not found")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	render.JSON(w, r, checkDomain(ctx, app.Host(), models.DefaultAppDomain(app), time.Now()))
}

// checkDomain looks up host in public DNS and fetches its certificate.
// platformHost is the app's platform name, which a custom host is
// expected to point at.
func checkDomain(ctx context.Context, host, platformHost string, now time.Time) DomainStatus {
	managed := strings.HasSuffix(host, "."+models.AppsDomainSuffix)
	st := DomainStatus{Host: host, Managed: managed}
	st.DNS = checkDNS(ctx, host, platformHost, managed, now)
	if len(st.DNS.Addresses) == 0 {
		st.Certificate.Message = "Can't check the certificate until the address resolves."
		return st
	}
	st.Certificate = checkCertificate(ctx, st.DNS.Addresses[0], host, now)
	return st
}

func checkDNS(ctx context.Context, host, platformHost string, managed bool, now time.Time) DomainDNS {
	d := DomainDNS{CheckedAt: now.UTC(), Addresses: []string{}}
	if !managed {
		d.ExpectedCNAME = platformHost
	}
	addrs, err := domainLookupHost(ctx, host)
	if err != nil || len(addrs) == 0 {
		if managed {
			d.Message = "The address isn't in public DNS yet. New addresses usually appear within a few minutes."
		} else {
			d.Message = "The domain doesn't resolve. Add a CNAME record pointing it at " + platformHost + "."
		}
		return d
	}
	sort.Strings(addrs)
	d.Addresses = addrs
	if cname, err := domainLookupCNAME(ctx, host); err == nil {
		cname = strings.TrimSuffix(cname, ".")
		if cname != host {
			d.CNAME = cname
		}
	}
	if managed {
		d.Found = true
		d.Message = "The address resolves."
		return d
	}
	if d.CNAME == platformHost {
		d.Found = true
		d.Message = "The domain points at your app."
		return d
	}
	// Not a direct CNAME (an apex record, or a chain): fine as long as it
	// lands on the same addresses.
	want, err := domainLookupHost(ctx, platformHost)
	if err == nil && overlaps(addrs, want) {
		d.Found = true
		d.Message = "The domain points at your app."
		return d
	}
	d.Message = "The domain resolves, but not to your app. Point a CNAME record at " + platformHost + "."
	return d
}

func checkCertificate(ctx context.Context, addr, host string, now time.Time) DomainCertificate {
	cert, err := domainPeerCertificate(ctx, addr, host)
	if err != nil {
		var hostErr x509.HostnameError
		var unknown x509.UnknownAuthorityError
		var invalid x509.CertificateInvalidError
		switch {
		case errors.As(err, &hostErr):
			return DomainCertificate{Message: "The certificate served isn't for this address yet. Certificates are usually issued within a few minutes."}
		case errors.As(err, &unknown):
			return DomainCertificate{Message: "The certificate served isn't trusted yet (it's a temporary one). A trusted one is usually issued within a few minutes."}
		case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
			return DomainCertificate{Message: "The certificate has expired."}
		default:
			return DomainCertificate{Message: "Couldn't connect over HTTPS to check the certificate."}
		}
	}
	notAfter := cert.NotAfter.UTC()
	c := DomainCertificate{Ready: true, Issuer: cert.Issuer.CommonName, NotAfter: &notAfter, Message: "The certificate is trusted."}
	if left := notAfter.Sub(now); left < 7*24*time.Hour {
		c.Message = "The certificate is trusted but expires within a week; it should renew on its own."
	}
	return c
}

func overlaps(a, b []string) bool {
	seen := make(map[string]bool, len(a))
	for _, x := range a {
		seen[x] = true
	}
	for _, y := range b {
		if seen[y] {
			return true
		}
	}
	return false
}
