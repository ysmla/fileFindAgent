package model

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEndpoints(t *testing.T) {
	for base, want := range map[string]string{
		"https://example.org":                       "https://example.org/v1/chat/completions",
		"https://example.org/custom/v1/":            "https://example.org/custom/v1/chat/completions",
		"http://localhost:8080/v1/chat/completions": "http://localhost:8080/v1/chat/completions",
		"http://[::1]:8080":                         "http://[::1]:8080/v1/chat/completions",
	} {
		c := Config{BaseURL: base, Model: "m"}
		if c.Validate() != nil || c.endpoint() != want {
			t.Error(base)
		}
	}
	for _, base := range []string{"http://example.org", "https://key@example.org", "file:///C:/", "https://example.org/?api_key=secret", "https://example.org/#token", "http://localhost.evil.invalid"} {
		if (Config{BaseURL: base, Model: "m"}).Validate() == nil {
			t.Errorf("accepted %s", base)
		}
	}
}

func TestSafeErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect/chat/completions":
			http.Redirect(w, r, "/leak", http.StatusTemporaryRedirect)
		case "/leak":
			t.Error("followed redirect")
		case "/big/chat/completions":
			fmt.Fprint(w, strings.Repeat("secret", 50000))
		case "/plain/chat/completions":
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"secret"}}]}`)
		case "/invalid/chat/completions":
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"type":"function","function":{"name":"ping","arguments":"{}"}}]}}]}`)
		default:
			http.Error(w, "secret", 401)
		}
	}))
	defer srv.Close()
	for _, path := range []string{"/redirect", "/big", "/plain", "/invalid", "/unauthorized"} {
		c := Config{BaseURL: srv.URL + path, Model: "test", APIKey: "secret"}
		if err := Test(t.Context(), c); err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), srv.URL) {
			t.Fatal(err)
		}
	}
}
