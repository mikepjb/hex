package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hex/internal/auth"
	"hex/internal/config"
	"hex/internal/usage"
)

// usageTestConfig is a config with one provider that declares a usage: block
// and one that publishes nothing, so both branches of usageLines are covered.
func usageTestConfig(usage_url string) config.Config {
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

func TestUsageLinesReadsDeclaredEndpoint(t *testing.T) {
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

	store, err := auth.Open(t.TempDir() + "/auth.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set("acme", "acme-key"); err != nil {
		t.Fatal(err)
	}

	lines := usageLines(context.Background(), usageTestConfig(server.URL), store, "")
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

// A provider whose allowance cannot be read is one line saying so: the other
// providers' meters must still be printed.
func TestUsageLinesReportsFailureWithoutDroppingOthers(t *testing.T) {
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failing.Close()

	store, err := auth.Open(t.TempDir() + "/auth.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set("acme", "acme-key"); err != nil {
		t.Fatal(err)
	}

	lines := usageLines(context.Background(), usageTestConfig(failing.URL), store, "")
	if len(lines) != 1 || !strings.Contains(lines[0], "unknown") {
		t.Fatalf("expected one unknown line for the failing endpoint, got %v", lines)
	}
	if !strings.Contains(lines[0], "500") {
		t.Fatalf("the failure should say why: %v", lines)
	}
}

func TestUsageLinesReportsUnsignedProvider(t *testing.T) {
	store, err := auth.Open(t.TempDir() + "/auth.json")
	if err != nil {
		t.Fatal(err)
	}
	spec_url := "https://acme.example/usage"
	lines := usageLines(context.Background(), usageTestConfig(spec_url), store, "")
	if len(lines) != 1 || !strings.Contains(lines[0], "not signed in") {
		t.Fatalf("expected a not-signed-in line, got %v", lines)
	}
}

// Host allowlisting applies to allowance reads too: a provider this machine may
// not talk to must not be contacted, or listed.
func TestUsageLinesSkipsDisallowedProvider(t *testing.T) {
	contacted := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contacted = true
		_ = json.NewEncoder(w).Encode(map[string]any{"meters": []map[string]any{}})
	}))
	defer server.Close()

	cfg := usageTestConfig(server.URL)
	prov := cfg.Providers["acme"]
	prov.AllowedHosts = []string{"some-other-host"}
	cfg.Providers["acme"] = prov

	store, err := auth.Open(t.TempDir() + "/auth.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set("acme", "acme-key"); err != nil {
		t.Fatal(err)
	}

	lines := usageLines(context.Background(), cfg, store, "this-host")
	if len(lines) != 0 {
		t.Fatalf("a disallowed provider must be skipped, got %v", lines)
	}
	if contacted {
		t.Fatal("a disallowed provider must not be contacted")
	}
}

func TestMeterSummaryText(t *testing.T) {
	meter := usage.Meter{Provider: "hyper", Label: "hypercredits", Left: 1234}
	if got := meter.Summary(); got != "hyper · hypercredits: 1234 left" {
		t.Fatalf("unexpected summary: %q", got)
	}
}
