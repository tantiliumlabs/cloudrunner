package handlers

import (
	"context"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"strings"
	"testing"
	"time"
)

// stubDomain answers DNS from the maps given and serves cert (or certErr)
// for every address.
func stubDomain(t *testing.T, hosts map[string][]string, cnames map[string]string, cert *x509.Certificate, certErr error) {
	t.Helper()
	oldHost, oldCNAME, oldCert := domainLookupHost, domainLookupCNAME, domainPeerCertificate
	t.Cleanup(func() { domainLookupHost, domainLookupCNAME, domainPeerCertificate = oldHost, oldCNAME, oldCert })
	domainLookupHost = func(_ context.Context, h string) ([]string, error) {
		if a, ok := hosts[h]; ok {
			return a, nil
		}
		return nil, errors.New("no such host")
	}
	domainLookupCNAME = func(_ context.Context, h string) (string, error) {
		if c, ok := cnames[h]; ok {
			return c + ".", nil
		}
		return h + ".", nil
	}
	domainPeerCertificate = func(context.Context, string, string) (*x509.Certificate, error) { return cert, certErr }
}

var domainNow = time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)

func leaf(notAfter time.Time) *x509.Certificate {
	return &x509.Certificate{Issuer: pkix.Name{CommonName: "R11"}, NotAfter: notAfter}
}

const platformHost = "shop-cs1.apps.example.com"

func TestCheckDomainPlatformNameResolvingWithTrustedCert(t *testing.T) {
	stubDomain(t, map[string][]string{platformHost: {"203.0.113.9", "203.0.113.5"}}, nil, leaf(domainNow.Add(60*24*time.Hour)), nil)
	st := checkDomain(context.Background(), platformHost, platformHost, domainNow)

	if !st.Managed || !st.DNS.Found || st.DNS.ExpectedCNAME != "" {
		t.Errorf("dns %+v managed=%v", st.DNS, st.Managed)
	}
	if st.DNS.Addresses[0] != "203.0.113.5" {
		t.Errorf("addresses not sorted: %v", st.DNS.Addresses)
	}
	if !st.Certificate.Ready || st.Certificate.Issuer != "R11" || st.Certificate.NotAfter == nil {
		t.Errorf("certificate %+v", st.Certificate)
	}
}

func TestCheckDomainPlatformNameNotInDNSYet(t *testing.T) {
	stubDomain(t, nil, nil, nil, nil)
	st := checkDomain(context.Background(), platformHost, platformHost, domainNow)
	if st.DNS.Found || len(st.DNS.Addresses) != 0 || !strings.Contains(st.DNS.Message, "few minutes") {
		t.Errorf("dns %+v", st.DNS)
	}
	if st.Certificate.Ready || !strings.Contains(st.Certificate.Message, "until the address resolves") {
		t.Errorf("certificate %+v", st.Certificate)
	}
}

func TestCheckDomainCustomCNAMEToPlatform(t *testing.T) {
	stubDomain(t,
		map[string][]string{"shop.example.com": {"203.0.113.9"}, platformHost: {"203.0.113.9"}},
		map[string]string{"shop.example.com": platformHost},
		leaf(domainNow.Add(3*24*time.Hour)), nil)
	st := checkDomain(context.Background(), "shop.example.com", platformHost, domainNow)
	if st.Managed || !st.DNS.Found || st.DNS.ExpectedCNAME != platformHost || st.DNS.CNAME != platformHost {
		t.Errorf("dns %+v", st.DNS)
	}
	if !st.Certificate.Ready || !strings.Contains(st.Certificate.Message, "expires within a week") {
		t.Errorf("certificate %+v", st.Certificate)
	}
}

func TestCheckDomainCustomPointingElsewhere(t *testing.T) {
	stubDomain(t,
		map[string][]string{"shop.example.com": {"198.51.100.1"}, platformHost: {"203.0.113.9"}},
		nil, nil, x509.HostnameError{Certificate: &x509.Certificate{}, Host: "shop.example.com"})
	st := checkDomain(context.Background(), "shop.example.com", platformHost, domainNow)
	if st.DNS.Found || !strings.Contains(st.DNS.Message, "not to your app") {
		t.Errorf("dns %+v", st.DNS)
	}
	if st.Certificate.Ready || !strings.Contains(st.Certificate.Message, "isn't for this address") {
		t.Errorf("certificate %+v", st.Certificate)
	}
}

func TestCheckDomainUntrustedCertificate(t *testing.T) {
	stubDomain(t, map[string][]string{platformHost: {"203.0.113.9"}}, nil, nil, x509.UnknownAuthorityError{})
	st := checkDomain(context.Background(), platformHost, platformHost, domainNow)
	if st.Certificate.Ready || !strings.Contains(st.Certificate.Message, "temporary") {
		t.Errorf("certificate %+v", st.Certificate)
	}
}
