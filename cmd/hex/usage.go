package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"hex/internal/auth"
	"hex/internal/config"
	"hex/internal/usage"
)

// runUsage prints how much is left on each configured provider's account. It
// is the CLI half of the allowance readers in internal/usage: display-only, so
// a provider that publishes no allowance, a missing credential, or an endpoint
// that fails is reported as a line rather than as a non-zero exit that would
// make `hex usage` unusable in a script.
func runUsage(args []string) int {
	cfg_path, err := config.Path(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex usage: %v\n", err)
		return 1
	}
	cfg, err := config.Load(cfg_path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex usage: %v\n", err)
		return 1
	}
	store, err := auth.Open(auth.Path(cfg_path, os.Getenv))
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex usage: %v\n", err)
		return 1
	}
	hostname, _ := os.Hostname()
	lines := usageLines(context.Background(), cfg, store, hostname)
	if len(lines) == 0 {
		fmt.Println("no provider publishes a remaining allowance")
		return 0
	}
	for _, line := range lines {
		fmt.Println(line)
	}
	return 0
}

// usageLines reads every configured provider that declares an allowance and
// renders one line per meter. Providers without a usage: block (and not Hyper)
// are left out entirely rather than listed as unknown, because "this provider
// does not report a balance" is not a state the user can act on.
func usageLines(
	ctx context.Context,
	cfg config.Config,
	store *auth.Store,
	hostname string,
) []string {
	var lines []string
	for _, name := range sortedProviderNames(cfg.Providers) {
		prov := cfg.Providers[name]
		if !cfg.ProviderAllowed(name, hostname) {
			continue
		}
		reader := usage.Reader(name, prov)
		if reader == nil {
			continue
		}
		lines = append(lines, providerUsageLines(ctx, name, prov, store, reader)...)
	}
	return lines
}

// providerUsageLines fetches one provider's meters under a short deadline so a
// hanging endpoint cannot hold up the other providers.
func providerUsageLines(
	ctx context.Context,
	name string,
	prov config.Provider,
	store *auth.Store,
	reader usage.Fetcher,
) []string {
	timeout_ctx, cancel := context.WithTimeout(ctx, usage_timeout)
	defer cancel()
	bearer, _ := store.ResolveBearer(timeout_ctx, name, prov.APIKeyEnv, os.Getenv)
	if bearer == "" {
		return []string{fmt.Sprintf("%s: not signed in", name)}
	}
	meters, err := reader(timeout_ctx, bearer)
	if err != nil {
		return []string{fmt.Sprintf("%s: unknown (%v)", name, err)}
	}
	lines := make([]string, 0, len(meters))
	for _, meter := range meters {
		lines = append(lines, meter.Summary())
	}
	return lines
}

// usage_timeout bounds one provider's allowance read. The reader has its own
// HTTP timeout; the deadline here also covers the OAuth refresh a stale bearer
// can trigger, which is the slower of the two.
const usage_timeout = 15 * time.Second
