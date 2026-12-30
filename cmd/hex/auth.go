package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"sort"
	"strings"

	"golang.org/x/term"

	"hex/internal/auth"
	"hex/internal/config"
)

func runAuth(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: hex auth <login|set|status>")
		return 2
	}
	cfg_path, err := config.Path(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex auth: %v\n", err)
		return 1
	}
	cfg, err := config.Load(cfg_path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex auth: %v\n", err)
		return 1
	}
	store, err := auth.Open(auth.Path(cfg_path, os.Getenv))
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex auth: %v\n", err)
		return 1
	}

	switch args[0] {
	case "login":
		return runAuthLogin(store, args[1:])
	case "set":
		return runAuthSet(store, args[1:])
	case "status":
		return runAuthStatus(cfg, store)
	default:
		fmt.Fprintf(os.Stderr, "hex auth: unknown subcommand %q\n", args[0])
		return 2
	}
}

func runAuthLogin(store *auth.Store, args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: hex auth login <hyper|openai>")
		return 2
	}
	provider_name := strings.ToLower(strings.TrimSpace(args[0]))
	ctx := context.Background()

	var sess auth.OAuthSession
	var err error
	switch provider_name {
	case "hyper":
		sess, err = auth.SignInHyper(
			ctx,
			auth.HyperConfig{},
			auth.OpenBrowser,
			func(code string, verify_url string) {
				fmt.Printf("Open %s and enter code: %s\n", verify_url, code)
			},
		)
	case "openai":
		sess, err = auth.SignInOpenAI(
			ctx,
			auth.OpenAIConfig{HostID: store.HostID()},
			auth.OpenBrowser,
			func(auth_url string) {
				fmt.Printf("Opening browser for OpenAI sign-in:\n%s\n", auth_url)
			},
		)
	default:
		fmt.Fprintf(os.Stderr, "hex auth login: OAuth supported for 'hyper' and 'openai' "+
			"(use 'hex auth set %s' for API keys)\n", provider_name)
		return 2
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex auth login: %v\n", err)
		return 1
	}
	if err := store.SetOAuth(provider_name, sess); err != nil {
		fmt.Fprintf(os.Stderr, "hex auth login: %v\n", err)
		return 1
	}
	if err := store.Save(); err != nil {
		fmt.Fprintf(os.Stderr, "hex auth login: save auth store: %v\n", err)
		return 1
	}
	fmt.Printf("signed in to %s\n", provider_name)
	return 0
}

func runAuthSet(store *auth.Store, args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: hex auth set <provider>")
		return 2
	}
	provider_name := strings.TrimSpace(args[0])
	secret, err := promptSecret(fmt.Sprintf("API key for %s: ", provider_name))
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex auth set: %v\n", err)
		return 1
	}
	defer clear(secret)

	if err := store.Set(provider_name, string(secret)); err != nil {
		fmt.Fprintf(os.Stderr, "hex auth set: %v\n", err)
		return 1
	}
	if err := store.Save(); err != nil {
		fmt.Fprintf(os.Stderr, "hex auth set: save auth store: %v\n", err)
		return 1
	}
	fmt.Printf("saved API key for %s\n", provider_name)
	return 0
}

func runAuthStatus(cfg config.Config, store *auth.Store) int {
	names := make([]string, 0, len(cfg.Providers))
	for name := range cfg.Providers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		prov := cfg.Providers[name]
		status := providerAuthStatus(store, name, prov)
		fmt.Printf("%-12s %-10s %s\n", name, status, prov.DisplayURL())
	}
	return 0
}

// providerAuthStatus is how a provider authenticates, for the status listing.
// A provider with a credential_command reads as "command" rather than "none":
// its bearer comes from that command, not from the store, so reporting the
// store's view would say "none" about a provider that works.
func providerAuthStatus(store *auth.Store, name string, prov config.Provider) string {
	if len(prov.CredentialCommand) > 0 {
		return "command"
	}
	return store.Status(name, prov.APIKeyEnv, os.Getenv)
}

func promptSecret(label string) ([]byte, error) {
	fmt.Fprint(os.Stderr, label)
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		bytes_read, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		return bytes_read, err
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	return []byte(strings.TrimRight(line, "\r\n")), err
}
