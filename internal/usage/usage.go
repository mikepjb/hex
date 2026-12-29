// Package usage answers "how much is left on the account". Each provider
// reports that differently, so there are two readers: the built-in one for
// Hyper's own /v1/credits endpoint, and a generic one driven by the provider's
// usage: block in config, so a provider Hex has never heard of needs no code.
//
// Reading an allowance is display-only: nothing here is consulted before a
// request is sent, and a failure to read one is reported as "unknown" rather
// than as an error that blocks work.
package usage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"hex/internal/config"
)

const (
	usage_resp_bytes_max int64 = 64 << 10
	usage_timeout              = 10 * time.Second
	// hyper_credits_path is Hyper's credit balance, relative to the origin:
	// a provider's base_url carries the /v1 suffix its chat endpoint needs, so
	// the balance lives one level up from the configured base.
	hyper_credits_path = "/v1/credits"
)

// Meter is one allowance a provider reports: what it covers, how much is left,
// and when it refills.
type Meter struct {
	Provider string
	Group    string
	Label    string
	// Left is the allowance remaining. At or below 1 it is read as a share of
	// the limit; above it, as a raw amount, such as a credit balance.
	Left     float64
	ResetAt  time.Time
	HasReset bool
}

// IsFraction reports whether the provider stated the allowance as a share
// rather than an amount.
func (meter Meter) IsFraction() bool { return meter.Left <= 1 }

// PercentLeft is the share still available, to the nearest percent.
func (meter Meter) PercentLeft() int {
	left := min(max(meter.Left, 0), 1)
	return int(left*100 + 0.5)
}

// Name is the meter's label qualified by the provider and group, which is what
// a list of several providers' allowances needs to tell its rows apart.
func (meter Meter) Name() string {
	parts := []string{meter.Provider}
	if meter.Group != "" {
		parts = append(parts, meter.Group)
	}
	if meter.Label != "" {
		parts = append(parts, meter.Label)
	}
	return strings.Join(parts, " · ")
}

// Summary renders the meter as one line for the CLI and the usage modal.
func (meter Meter) Summary() string {
	var out strings.Builder
	out.WriteString(meter.Name())
	out.WriteString(": ")
	if meter.IsFraction() {
		fmt.Fprintf(&out, "%d%% left", meter.PercentLeft())
	} else {
		out.WriteString(strconv.FormatFloat(meter.Left, 'f', -1, 64))
		out.WriteString(" left")
	}
	if meter.HasReset {
		out.WriteString(" · resets in ")
		out.WriteString(untilLabel(time.Until(meter.ResetAt)))
	}
	return out.String()
}

// untilLabel renders a duration as the coarse unit a reset time is read in.
func untilLabel(d time.Duration) string {
	switch {
	case d <= 0:
		return "a moment"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// Fetcher reads a provider's remaining allowance with a bearer credential.
// It is a func rather than an interface so a caller can pass a stub in a test
// without defining a type.
type Fetcher func(ctx context.Context, bearer string) ([]Meter, error)

// Reader builds the fetcher for one provider: the built-in reader when the
// provider is Hyper, the declared usage: block when the config carries one, and
// nil when the provider publishes no allowance at all.
func Reader(name string, provider config.Provider) Fetcher {
	if provider.Usage != nil && strings.TrimSpace(provider.Usage.URL) != "" {
		spec := *provider.Usage
		return func(ctx context.Context, bearer string) ([]Meter, error) {
			meters, err := Fetch(ctx, &spec, bearer)
			for idx := range meters {
				meters[idx].Provider = name
			}
			return meters, err
		}
	}
	if name == "hyper" {
		base_url := provider.BaseURL
		return func(ctx context.Context, bearer string) ([]Meter, error) {
			meters, err := HyperCredits(ctx, base_url, bearer)
			for idx := range meters {
				meters[idx].Provider = name
			}
			return meters, err
		}
	}
	return nil
}

// HyperCredits reads the hypercredit balance from Hyper's /v1/credits. A team
// with hypercredit display turned off is reported in dollars instead, which is
// a real balance and is shown rather than hidden: the number is still what is
// left on the account.
func HyperCredits(ctx context.Context, base_url string, bearer string) ([]Meter, error) {
	endpoint, err := creditsURL(base_url)
	if err != nil {
		return nil, err
	}
	raw, err := doUsageRequest(ctx, http.MethodGet, endpoint, nil, bearer)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Balance    *float64 `json:"balance"`
		BalanceUSD *float64 `json:"balance_usd"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("decode credits response: %w", err)
	}
	if payload.Balance != nil {
		return []Meter{{Label: "hypercredits", Left: *payload.Balance}}, nil
	}
	if payload.BalanceUSD != nil {
		return []Meter{{Label: "USD", Left: *payload.BalanceUSD}}, nil
	}
	return nil, errors.New("credits response reported no balance")
}

// creditsURL turns a provider's chat base_url into the credits endpoint. The
// configured base carries the /v1 the chat endpoint needs, and the balance sits
// beside it rather than under it.
func creditsURL(base_url string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(base_url))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("hyper usage: invalid base_url %q", base_url)
	}
	return parsed.Scheme + "://" + parsed.Host + hyper_credits_path, nil
}

// Fetch reads the meters a declared usage: block describes. The document is
// walked with dotted paths (and [*] to fan out over an array), which is all the
// shape needs: one number and the label beside it.
func Fetch(ctx context.Context, spec *config.UsageSpec, bearer string) ([]Meter, error) {
	if spec == nil || strings.TrimSpace(spec.URL) == "" {
		return nil, errors.New("provider declares no usage endpoint")
	}
	method := strings.ToUpper(strings.TrimSpace(spec.Method))
	if method == "" {
		method = http.MethodGet
	}
	var body io.Reader
	if method == http.MethodPost {
		payload := strings.TrimSpace(spec.Body)
		if payload == "" {
			payload = "{}"
		}
		body = strings.NewReader(payload)
	}
	raw, err := doUsageRequest(ctx, method, spec.URL, body, bearer)
	if err != nil {
		return nil, err
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("decode usage response: %w", err)
	}
	meters := collectMeters(doc, spec)
	if len(meters) == 0 {
		return nil, errors.New("usage endpoint reported no meter")
	}
	return meters, nil
}

// collectMeters reads one meter per node under the spec's meters path, or one
// meter for the whole document when the path is empty.
func collectMeters(doc any, spec *config.UsageSpec) []Meter {
	nodes := []any{doc}
	if path := strings.TrimSpace(spec.Meters); path != "" {
		nodes = walk(doc, path)
	}
	meters := make([]Meter, 0, len(nodes))
	for _, node := range nodes {
		meter, ok := meterAt(node, spec)
		if !ok {
			continue
		}
		meters = append(meters, meter)
	}
	return meters
}

// meterAt reads one meter out of a node, reporting false when the node carries
// no amount at all: an unreadable field is a meter that is not reported, never
// a zero balance that reads as a spent account.
func meterAt(node any, spec *config.UsageSpec) (Meter, bool) {
	left, ok := numberAt(node, spec.Left)
	if !ok {
		return Meter{}, false
	}
	meter := Meter{Label: textAt(node, spec.Label), Left: left}
	if meter.Label == "" {
		meter.Label = strings.TrimSpace(spec.Title)
	}
	if reset := textAt(node, spec.Reset); reset != "" {
		if at, err := time.Parse(time.RFC3339, reset); err == nil {
			meter.ResetAt = at
			meter.HasReset = true
		}
	}
	return meter, true
}

// textAt reads a string field at a path, returning "" when the path is empty
// or names nothing.
func textAt(node any, path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	for _, found := range walk(node, path) {
		if text, ok := found.(string); ok {
			return strings.TrimSpace(text)
		}
	}
	return ""
}

// numberAt reads a numeric field at a path. A numeric string is accepted too,
// because the plans that report a percentage tend to quote it.
func numberAt(node any, path string) (float64, bool) {
	path = strings.TrimSpace(path)
	if path == "" {
		return 0, false
	}
	for _, found := range walk(node, path) {
		switch value := found.(type) {
		case float64:
			return value, true
		case string:
			if parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64); err == nil {
				return parsed, true
			}
		}
	}
	return 0, false
}

// walk resolves a dotted path against a decoded document, returning every node
// it names. A segment ending in [*] fans out over an array, so "buckets[*]" is
// every bucket; a path naming a single value yields that one value.
func walk(doc any, path string) []any {
	current := []any{doc}
	for _, segment := range strings.Split(path, ".") {
		key, fan_out := strings.CutSuffix(segment, "[*]")
		next := make([]any, 0, len(current))
		for _, node := range current {
			next = append(next, descend(node, key, fan_out)...)
		}
		current = next
		if len(current) == 0 {
			return nil
		}
	}
	return current
}

// descend steps one path segment into a node: an object is indexed by key, and
// a [*] segment fans out over the array that key holds.
func descend(node any, key string, fan_out bool) []any {
	if fan_out {
		if items := asArray(node, key); items != nil {
			return items
		}
		if key == "" {
			if items, ok := node.([]any); ok {
				return items
			}
		}
		return nil
	}
	if object, ok := node.(map[string]any); ok {
		if found, ok := object[key]; ok {
			return []any{found}
		}
		return nil
	}
	if items, ok := node.([]any); ok {
		if index, err := strconv.Atoi(key); err == nil && index >= 0 && index < len(items) {
			return []any{items[index]}
		}
	}
	return nil
}

// asObject reads a node as an object, which is the only shape a key indexes.
func asObject(node any) map[string]any {
	if object, ok := node.(map[string]any); ok {
		return object
	}
	return map[string]any{}
}

// asArray indexes a node's named array field, which is what a [*] segment fans
// out over.
func asArray(node any, key string) []any {
	found, ok := asObject(node)[key]
	if !ok {
		return nil
	}
	items, _ := found.([]any)
	return items
}

// doUsageRequest performs the call the two readers share and returns the raw
// body. A non-200 is an error naming the status: a refused credential reads as
// "cannot say how much is left", which is the truthful answer.
func doUsageRequest(
	ctx context.Context,
	method string,
	endpoint string,
	body io.Reader,
	bearer string,
) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, err
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.Header.Set("Accept", "application/json")
	if method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: usage_timeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, usage_resp_bytes_max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > usage_resp_bytes_max {
		return nil, errors.New("usage response exceeded size limit")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("usage endpoint returned HTTP %d", resp.StatusCode)
	}
	return raw, nil
}

// Credentials resolves the bearer for one provider. It is a func so this
// package does not need the auth store: cmd/hex and the TUI both pass their
// own resolver, and a test passes a stub.
type Credentials func(ctx context.Context, provider string, env_var string) string

// Account is one provider's allowance as the caller should show it: the meters
// when they could be read, or the one reason they could not. An account is
// returned for every provider that declares an allowance, so a list of them is
// the whole picture rather than only the happy cases.
type Account struct {
	Provider string
	Meters   []Meter
	// Problem is why no meter is here: "not signed in" or the fetch failure.
	Problem string
}

// Lines renders the account as the lines a list surface shows: one per meter,
// or the single problem line.
func (account Account) Lines() []string {
	if account.Problem != "" {
		return []string{account.Provider + ": " + account.Problem}
	}
	lines := make([]string, 0, len(account.Meters))
	for _, meter := range account.Meters {
		lines = append(lines, meter.Summary())
	}
	return lines
}

// Accounts reads the allowance of every configured provider that publishes one
// and this host may talk to. A provider with no usage: block (and not Hyper) is
// left out entirely rather than listed as unknown, because "this provider does
// not report a balance" is not a state the user can act on.
func Accounts(
	ctx context.Context,
	cfg config.Config,
	creds Credentials,
	hostname string,
) []Account {
	names := make([]string, 0, len(cfg.Providers))
	for name := range cfg.Providers {
		names = append(names, name)
	}
	sort.Strings(names)
	accounts := make([]Account, 0, len(names))
	for _, name := range names {
		provider := cfg.Providers[name]
		if !cfg.ProviderAllowed(name, hostname) {
			continue
		}
		reader := Reader(name, provider)
		if reader == nil {
			continue
		}
		accounts = append(accounts, readAccount(ctx, name, provider, reader, creds))
	}
	return accounts
}

// readAccount fetches one provider's meters under its own deadline, so an
// endpoint that hangs cannot hold up the providers beside it.
func readAccount(
	ctx context.Context,
	name string,
	provider config.Provider,
	reader Fetcher,
	creds Credentials,
) Account {
	account := Account{Provider: name}
	timeout_ctx, cancel := context.WithTimeout(ctx, account_timeout)
	defer cancel()
	bearer := creds(timeout_ctx, name, provider.APIKeyEnv)
	if bearer == "" {
		account.Problem = "not signed in"
		return account
	}
	meters, err := reader(timeout_ctx, bearer)
	if err != nil {
		account.Problem = "unknown (" + err.Error() + ")"
		return account
	}
	account.Meters = meters
	return account
}

// account_timeout bounds one provider's allowance read. The reader has its own
// HTTP timeout; the deadline here also covers the credential refresh a stale
// bearer can trigger, which is the slower of the two.
const account_timeout = 15 * time.Second
