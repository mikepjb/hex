package usage

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hex/internal/config"
)

// accountsTestConfig has one provider that declares a usage: block and one that
// publishes nothing, so both branches of Accounts are covered.
func accountsTestConfig(usage_url string) config.Config {
	return config.Config{
		Providers: map[string]config.Provider{
			"acme": {
				BaseURL: "https://acme.example/v1",
				Usage: &config.UsageSpec{
					URL:    usage_url,
					Meters: "meters[*]",
					Label:  "name",
					Left:   "left",
				},
			},
			"local": {BaseURL: "http://127.0.0.1:7777/v1"},
		},
	}
}

func keyCredential(bearer string) Credentials {
	return func(context.Context, string, string) string { return bearer }
}

func TestAccountsReadsDeclaredEndpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer acme-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"meters": []map[string]any{
				{"name": "daily", "left": 0.4},
				{"name": "monthly", "left": 12},
			},
		})
	}))
	defer server.Close()

	accounts := Accounts(
		context.Background(),
		accountsTestConfig(server.URL),
		keyCredential("acme-key"),
		"",
	)
	if len(accounts) != 1 || accounts[0].Provider != "acme" {
		t.Fatalf("expected one acme account, got %+v", accounts)
	}
	lines := accounts[0].Lines()
	joined := strings.Join(lines, "\n")
	if len(lines) != 2 {
		t.Fatalf("expected one line per meter, got %v", lines)
	}
	if !strings.Contains(joined, "acme · daily: 40% left") {
		t.Fatalf("expected the fraction meter, got:\n%s", joined)
	}
	if !strings.Contains(joined, "acme · monthly: 12 left") {
		t.Fatalf("expected the raw balance meter, got:\n%s", joined)
	}
	if strings.Contains(joined, "local") {
		t.Fatalf("a provider with no allowance must not be listed:\n%s", joined)
	}
}

// A provider whose allowance cannot be read is one line saying so, so a caller
// listing several providers still shows the ones that worked.
func TestAccountsReportsFailureWithoutDroppingProviders(t *testing.T) {
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failing.Close()

	accounts := Accounts(
		context.Background(),
		accountsTestConfig(failing.URL),
		keyCredential("acme-key"),
		"",
	)
	if len(accounts) != 1 {
		t.Fatalf("expected the failing provider's account, got %+v", accounts)
	}
	lines := accounts[0].Lines()
	if len(lines) != 1 || !strings.Contains(lines[0], "unknown") {
		t.Fatalf("expected one unknown line for the failing endpoint, got %v", lines)
	}
	if !strings.Contains(lines[0], "500") {
		t.Fatalf("the failure should say why: %v", lines)
	}
}

func TestAccountsReportsUnsignedProvider(t *testing.T) {
	spec_url := "https://acme.example/usage"
	accounts := Accounts(
		context.Background(),
		accountsTestConfig(spec_url),
		keyCredential(""),
		"",
	)
	if len(accounts) != 1 {
		t.Fatalf("expected the unsigned provider's account, got %+v", accounts)
	}
	lines := accounts[0].Lines()
	if len(lines) != 1 || !strings.Contains(lines[0], "not signed in") {
		t.Fatalf("expected a not-signed-in line, got %v", lines)
	}
}

// Host allowlisting applies to allowance reads too: a provider this machine may
// not talk to must not be contacted, or listed.
func TestAccountsSkipsDisallowedProvider(t *testing.T) {
	contacted := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contacted = true
		_ = json.NewEncoder(w).Encode(map[string]any{"meters": []map[string]any{}})
	}))
	defer server.Close()

	cfg := accountsTestConfig(server.URL)
	prov := cfg.Providers["acme"]
	prov.AllowedHosts = []string{"some-other-host"}
	cfg.Providers["acme"] = prov

	accounts := Accounts(
		context.Background(), cfg, keyCredential("acme-key"), "this-host",
	)
	if len(accounts) != 0 {
		t.Fatalf("a disallowed provider must be skipped, got %+v", accounts)
	}
	if contacted {
		t.Fatal("a disallowed provider must not be contacted")
	}
}

func TestAccountLinesText(t *testing.T) {
	account := Account{
		Provider: "hyper",
		Meters:   []Meter{{Provider: "hyper", Label: "hypercredits", Left: 1234}},
	}
	if got := account.Lines(); len(got) != 1 ||
		got[0] != "hyper · hypercredits: 1234 left" {
		t.Fatalf("unexpected lines: %v", got)
	}
	problem := Account{Provider: "hyper", Problem: "not signed in"}
	if got := problem.Lines(); len(got) != 1 || got[0] != "hyper: not signed in" {
		t.Fatalf("unexpected problem lines: %v", got)
	}
}
