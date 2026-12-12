package webhook

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

func TestOnlyPublicAddresses(t *testing.T) {
	for _, a := range []string{
		"127.0.0.1", "10.0.0.1", "172.16.5.4", "192.168.1.1", "169.254.169.254", "100.64.0.1", "0.0.0.0", "224.0.0.1",
		"255.255.255.255", "198.18.0.1", "::1", "::", "fe80::1", "fc00::1", "fd00:ec2::254", "ff02::1", "::ffff:10.0.0.1",
		"::ffff:169.254.169.254", "::10.0.0.1", "64:ff9b::a9fe:a9fe", "2002:a9fe:a9fe::1", "fec0::1",
	} {
		if public(netip.MustParseAddr(a)) {
			t.Errorf("%s counted as public", a)
		}
	}
	for _, a := range []string{"1.1.1.1", "8.8.8.8", "2606:4700::1111"} {
		if !public(netip.MustParseAddr(a)) {
			t.Errorf("%s refused", a)
		}
	}
}

func TestCheckURL(t *testing.T) {
	p := NewPoster()
	for _, u := range []string{
		"http://example.com/x", "https://", "ftp://example.com", "https://user:pw@example.com", "https://example.com:22/",
		"https://10.0.0.1/", "https://[::1]/", "https://169.254.169.254/latest/meta-data", "nonsense", "",
	} {
		if err := p.CheckURL(u); !errors.Is(err, ports.ErrWebhookAddress) {
			t.Errorf("%q: %v", u, err)
		}
	}
	if err := p.CheckURL("https://hooks.example.com:8443/a?b=c"); err != nil {
		t.Error(err)
	}
}

func tlsServer(t *testing.T, h http.HandlerFunc) (*httptest.Server, func(*http.Transport)) {
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	return srv, func(tr *http.Transport) {
		tr.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig
	}
}

// The name is fine; where it leads isn't.
func TestRefusesAPrivateAddressWhenConnecting(t *testing.T) {
	called := false
	srv, trust := tlsServer(t, func(http.ResponseWriter, *http.Request) { called = true })
	err := newPoster(public, trust).post(context.Background(), srv.URL, nil, []byte("{}"))
	if !errors.Is(err, ports.ErrWebhookAddress) || called {
		t.Fatalf("err %v, called %v", err, called)
	}
}

func TestPost(t *testing.T) {
	anywhere := func(netip.Addr) bool { return true }
	var gotBody, gotHeader string
	status := http.StatusNoContent
	srv, trust := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			t.Error("followed a redirect")
		}
		b, _ := io.ReadAll(r.Body)
		gotBody, gotHeader = string(b), r.Header.Get("X-Test")
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(status)
	})
	p := newPoster(anywhere, trust)
	if err := p.post(context.Background(), srv.URL, map[string]string{"X-Test": "1"}, []byte(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	if gotBody != `{"a":1}` || gotHeader != "1" {
		t.Fatalf("sent %q %q", gotBody, gotHeader)
	}
	for _, s := range []int{302, 404, 500} {
		status = s
		if err := p.post(context.Background(), srv.URL, nil, []byte("{}")); err == nil {
			t.Errorf("status %d counted as sent", s)
		}
	}
}
