package main

import (
	"context"
	"fmt"
	"os"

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
	accounts := usage.Accounts(context.Background(), cfg, storeCredential(store), hostname)
	if len(accounts) == 0 {
		fmt.Println("no provider publishes a remaining allowance")
		return 0
	}
	for _, account := range accounts {
		for _, line := range account.Lines() {
			fmt.Println(line)
		}
	}
	return 0
}

// storeCredential resolves a provider's bearer from the auth store, falling
// back to its API-key env var. A stale OAuth token is refreshed on the way
// through, so reading an allowance never reports a signed-in provider as
// signed out because its token expired an hour ago.
func storeCredential(store *auth.Store) usage.Credentials {
	return func(ctx context.Context, provider string, env_var string) string {
		bearer, _ := store.ResolveBearer(ctx, provider, env_var, os.Getenv)
		return bearer
	}
}
