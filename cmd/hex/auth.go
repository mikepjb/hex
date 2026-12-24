package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"

	"golang.org/x/term"

	"hex/internal/auth"
	"hex/internal/config"
	"hex/internal/server"
)

func runAuth(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: hex auth <login|set|status|unlock>")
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
	vault := auth.NewVault(auth.Path(cfg_path, os.Getenv))

	switch args[0] {
	case "login":
		return runAuthLogin(vault, args[1:])
	case "set":
		return runAuthSet(vault, args[1:])
	case "status":
		return runAuthStatus(cfg, vault)
	case "unlock":
		return runAuthUnlockDaemon()
	default:
		fmt.Fprintf(os.Stderr, "hex auth: unknown subcommand %q\n", args[0])
		return 2
	}
}

func runAuthLogin(vault *auth.Vault, args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: hex auth login <hyper|openai>")
		return 2
	}
	provider_name := strings.ToLower(strings.TrimSpace(args[0]))
	passphrase, err := promptSecret("Vault passphrase: ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex auth login: %v\n", err)
		return 1
	}
	defer clear(passphrase)

	if err := vault.Unlock(passphrase); err != nil {
		fmt.Fprintf(os.Stderr, "hex auth login: unlock vault: %v\n", err)
		return 1
	}

	ctx := context.Background()
	var sess auth.OAuthSession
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
			auth.OpenAIConfig{},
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
	if err := vault.SetOAuth(provider_name, sess); err != nil {
		fmt.Fprintf(os.Stderr, "hex auth login: %v\n", err)
		return 1
	}
	if err := vault.Save(passphrase); err != nil {
		fmt.Fprintf(os.Stderr, "hex auth login: save vault: %v\n", err)
		return 1
	}
	fmt.Printf("signed in to %s and saved to encrypted vault\n", provider_name)
	return 0
}

func runAuthSet(vault *auth.Vault, args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: hex auth set <provider>")
		return 2
	}
	provider_name := strings.TrimSpace(args[0])
	passphrase, err := promptSecret("Vault passphrase: ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex auth set: %v\n", err)
		return 1
	}
	defer clear(passphrase)

	if err := vault.Unlock(passphrase); err != nil {
		fmt.Fprintf(os.Stderr, "hex auth set: unlock vault: %v\n", err)
		return 1
	}
	secret, err := promptSecret(fmt.Sprintf("API key for %s: ", provider_name))
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex auth set: %v\n", err)
		return 1
	}
	defer clear(secret)

	if err := vault.Set(provider_name, string(secret)); err != nil {
		fmt.Fprintf(os.Stderr, "hex auth set: %v\n", err)
		return 1
	}
	if err := vault.Save(passphrase); err != nil {
		fmt.Fprintf(os.Stderr, "hex auth set: save vault: %v\n", err)
		return 1
	}
	fmt.Printf("saved encrypted API key for %s\n", provider_name)
	return 0
}

func runAuthStatus(cfg config.Config, vault *auth.Vault) int {
	if vault.Exists() && term.IsTerminal(int(os.Stdin.Fd())) {
		pass, err := promptSecret("Vault passphrase (Enter to skip): ")
		if err == nil && len(pass) > 0 {
			_ = vault.Unlock(pass)
			clear(pass)
		}
	}
	for name, prov := range cfg.Providers {
		status := vault.Status(name, prov.APIKeyEnv, os.Getenv)
		fmt.Printf("%-12s %-14s %s\n", name, status, prov.BaseURL)
	}
	return 0
}

func runAuthUnlockDaemon() int {
	data_dir, err := config.DataDir(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex auth unlock: %v\n", err)
		return 1
	}
	passphrase, err := promptSecret("Vault passphrase: ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex auth unlock: %v\n", err)
		return 1
	}
	defer clear(passphrase)

	client := server.NewUnixClient(server.SocketPath(data_dir))
	if err := client.UnlockAuth(context.Background(), string(passphrase)); err != nil {
		fmt.Fprintf(os.Stderr, "hex auth unlock: %v\n", err)
		return 1
	}
	fmt.Println("hex daemon auth vault unlocked in memory")
	return 0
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
