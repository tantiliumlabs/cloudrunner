package handlers

import "testing"

func TestSanitizeRedirectURIDefaults(t *testing.T) {
	t.Setenv("OAUTH_REDIRECT_ALLOWED_HOSTS", "")
	t.Setenv("FRONTEND_OAUTH_REDIRECT_URL", "")

	cases := map[string]bool{
		"http://localhost:3000/auth/callback":        true,
		"https://127.0.0.1:8443/auth/callback":       true,
		"https://platform.example.com/auth/callback": false, // deployments list their own domains
		"https://evil.example/steal":                 false,
		"https://localhost.evil.example/x":           false,
		"https://user@localhost/x":                   false,
		"javascript:alert(1)":                        false,
		"":                                           false,
	}
	for in, ok := range cases {
		got := sanitizeRedirectURI(in)
		if ok && got == "" {
			t.Errorf("%q was rejected, want allowed", in)
		}
		if !ok && got != "" {
			t.Errorf("%q was allowed as %q, want rejected", in, got)
		}
	}
}

func TestSanitizeRedirectURIConfiguredList(t *testing.T) {
	t.Setenv("OAUTH_REDIRECT_ALLOWED_HOSTS", "platform.example.com, *.apps.example.com")
	t.Setenv("FRONTEND_OAUTH_REDIRECT_URL", "https://login.example.com/cb")

	cases := map[string]bool{
		"https://platform.example.com/auth/callback": true,
		"http://platform.example.com/auth/callback":  false, // http only for localhost
		"https://a.apps.example.com/cb":              true,
		"https://apps.example.com/cb":                false, // subdomain entry only
		"https://login.example.com/cb":               true,  // the configured fallback's host
		"https://evilplatform.example.com/x":         false,
		"https://platform.example.com.evil.io/x":     false,
	}
	for in, ok := range cases {
		if got := sanitizeRedirectURI(in) != ""; got != ok {
			t.Errorf("sanitizeRedirectURI(%q) allowed=%v, want %v", in, got, ok)
		}
	}
}
