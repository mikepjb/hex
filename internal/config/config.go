package config

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	file_bytes_max          int64  = 64 << 10
	tool_rounds_default     uint32 = 128
	tool_rounds_max         uint32 = 256
	context_tokens_default  uint32 = 256_000
	context_tokens_max      uint32 = context_tokens_default
	model_name_bytes_max    uint32 = 256
	system_prompt_bytes_max uint32 = 64 << 10
	accent_color_default    string = "#78a9ff"
	config_file_mode               = 0o600
	// lsp_timeout_ms_max bounds a configured server timeout. A language server
	// that needs minutes to publish is one that should be disabled instead: the
	// wait is in the turn's path, not in a background job.
	lsp_timeout_ms_max uint32 = 120_000
	// mcp_timeout_ms_max bounds one MCP tool call: the same reasoning as
	// lsp_timeout_ms_max, since a slow server is in the turn's path too.
	mcp_timeout_ms_max uint32 = 120_000
	// rule_diff_additions_max is verify's added-line budget rule name. It is
	// repeated here rather than imported so config stays free of verify: config
	// is loaded by everything, and verify reads config.
	rule_diff_additions_max string = "diff-additions-max"
)

type Provider struct {
	// PromptCacheKey opts in to sending a session-stable cache routing key.
	PromptCacheKey bool `yaml:"prompt_cache_key,omitempty"`
	// Usage points at the endpoint reporting this provider's remaining
	// allowance, for providers that publish one and are not built in.
	Usage     *UsageSpec `yaml:"usage,omitempty"`
	BaseURL   string     `yaml:"base_url"`
	APIKeyEnv string     `yaml:"api_key_env,omitempty"`
	// CredentialCommand is a command whose stdout is the bearer, for a
	// provider that authenticates with a short-lived cloud token instead of an
	// API key Hex can hold. Vertex AI is the case it exists for:
	// `gcloud auth print-access-token` reads the machine's own Google
	// credential, so no key is ever stored in Hex or copied into an env var.
	// It is mutually exclusive with api_key_env, the same way an MCP server's
	// oauth block and static token are: two sources for one bearer is
	// ambiguous about which wins.
	CredentialCommand []string `yaml:"credential_command,omitempty"`
	Protocol          string   `yaml:"protocol,omitempty"`
	AllowedHosts      []string `yaml:"allowed_hosts,omitempty"`

	// declared_base_url is BaseURL as the file wrote it, kept while BaseURL
	// holds the expanded form. Saving a config (a profile edit is enough)
	// marshals this back instead, so a ${VAR} reference is not quietly
	// replaced on disk by the value it resolved to — which for a Vertex
	// endpoint is the project id.
	declared_base_url string `yaml:"-"`
}

// MarshalYAML writes the provider back in its declared form, so a config that
// referenced an environment variable keeps the reference after a save.
func (provider Provider) MarshalYAML() (any, error) {
	type plain Provider
	out := plain(provider)
	if out.declared_base_url != "" {
		out.BaseURL = out.declared_base_url
	}
	return out, nil
}

// UsageSpec declares how to read the remaining allowance a provider reports,
// so "how much is left on the account" needs no Hex code per provider. The
// document is walked with dotted paths (and `[*]` to iterate an array) rather
// than a query language: the whole shape is one number and the label beside it.
//
// Leaving every path empty reads the common flat report: the document itself
// is the allowance, its value the amount left.
type UsageSpec struct {
	// URL of the endpoint reporting the allowance. Required.
	URL string `yaml:"url"`
	// Method defaults to GET; a POST carries Body, defaulting to "{}".
	Method string `yaml:"method,omitempty"`
	Body   string `yaml:"body,omitempty"`
	// Meters is a path to the allowance report, one per entry, or "" when the
	// document itself is the single allowance.
	Meters string `yaml:"meters,omitempty"`
	// Label, Left and Reset name the fields inside each meter. Left is a
	// share of the limit at or below 1, and a raw amount above it, so a
	// balance of 1234 reads as 1234 while 0.4 reads as 40% left.
	Label string `yaml:"label,omitempty"`
	Left  string `yaml:"left,omitempty"`
	Reset string `yaml:"reset,omitempty"`
	// Title labels a meter that carries no label of its own, e.g. "Credits".
	Title string `yaml:"title,omitempty"`
}

func (provider Provider) IsAllowedOnHost(hostname string) bool {
	if len(provider.AllowedHosts) == 0 {
		return true
	}
	target := strings.ToLower(strings.TrimSpace(hostname))
	if target == "" {
		return false
	}
	for _, allowed := range provider.AllowedHosts {
		if strings.ToLower(strings.TrimSpace(allowed)) == target {
			return true
		}
	}
	return false
}

// DisplayURL is BaseURL with the parts that identify a tenant replaced. A cloud
// provider's endpoint carries the project, account or deployment in its path —
// `.../projects/my-project/locations/us-central1/...` — and that is not
// something to print in a settings modal, a status line, or a screenshot. The
// scheme and host stay: they say which service is being talked to, which is
// what the listing is for.
//
// The tail is replaced wholesale rather than one known segment being masked:
// `projects/<id>` is today's shape, a deployment or dataset name is tomorrow's,
// and a rule that only knew one of them would leak the other.
func (provider Provider) DisplayURL() string {
	raw := strings.TrimSpace(provider.BaseURL)
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return raw
	}
	// A base path that is only an API version ("/v1", "/v1beta") names the API,
	// not a resource, so it is safe to show; anything deeper is masked.
	segments := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(segments) == 0 || !isVersionSegment(segments[0]) {
		return parsed.Scheme + "://" + parsed.Host + "/…"
	}
	if len(segments) == 1 {
		return parsed.Scheme + "://" + parsed.Host + "/" + segments[0]
	}
	return parsed.Scheme + "://" + parsed.Host + "/" + segments[0] + "/…"
}

// isVersionSegment reports whether one path segment is an API version, e.g.
// "v1", "v1beta", "v2alpha1".
func isVersionSegment(segment string) bool {
	if len(segment) < 2 || segment[0] != 'v' {
		return false
	}
	rest := segment[1:]
	// The leading digits are required: "v" alone or "vertex" is not a version.
	digits := 0
	for index := 0; index < len(rest); index++ {
		char := rest[index]
		if char >= '0' && char <= '9' {
			digits++
			continue
		}
		break
	}
	if digits == 0 {
		return false
	}
	tail := rest[digits:]
	return tail == "" || tail == "alpha" || tail == "beta" || tail == "alpha1" ||
		tail == "beta1"
}

// HasLoopbackEndpoint reports whether BaseURL points back at this machine. A
// loopback provider is the one kind that is legitimately absent — a llama.cpp
// server on 127.0.0.1 is not always running — so its catalog refresh failing
// is an expected state rather than something to report.
func (provider Provider) HasLoopbackEndpoint() bool {
	parsed, err := url.Parse(strings.TrimSpace(provider.BaseURL))
	if err != nil || parsed.Host == "" {
		return false
	}
	host := strings.TrimSpace(parsed.Hostname())
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

type ModelChoice struct {
	Provider string `yaml:"provider"`
	Model    string `yaml:"model"`
	// ReasoningEffort overrides the built-in default effort for this model.
	// "none" suppresses the field entirely; empty defers to the default.
	ReasoningEffort string `yaml:"reasoning_effort,omitempty"`
}

func (choice *ModelChoice) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.ScalarNode:
		var spec string
		if err := node.Decode(&spec); err != nil {
			return err
		}
		provider, model, ok := strings.Cut(strings.TrimSpace(spec), "/")
		if !ok || provider == "" || model == "" {
			return fmt.Errorf("model choice %q must be 'provider/model'", spec)
		}
		choice.Provider = strings.TrimSpace(provider)
		choice.Model = strings.TrimSpace(model)
		return nil
	case yaml.MappingNode:
		type rawModelChoice ModelChoice
		var parsed rawModelChoice
		if err := node.Decode(&parsed); err != nil {
			return err
		}
		choice.Provider = strings.TrimSpace(parsed.Provider)
		choice.Model = strings.TrimSpace(parsed.Model)
		choice.ReasoningEffort = strings.TrimSpace(parsed.ReasoningEffort)
		return nil
	default:
		return errors.New("model choice must be 'provider/model' or {provider, model}")
	}
}

// Spec renders the choice as the canonical 'provider/model' reference.
func (choice ModelChoice) Spec() string {
	if choice.Provider == "" || choice.Model == "" {
		return ""
	}
	return choice.Provider + "/" + choice.Model
}

// SameModel compares two choices by the model they name, ignoring the
// reasoning effort attached to either. Allowlists and dedup key on the model,
// so setting an effort on one entry never drops it from a picker.
func (choice ModelChoice) SameModel(other ModelChoice) bool {
	return choice.Provider == other.Provider && choice.Model == other.Model
}

type Config struct {
	DefaultProfile   string               `yaml:"default_profile,omitempty"`
	Profiles         map[string]Profile   `yaml:"profiles,omitempty"`
	Models           []ModelChoice        `yaml:"models,omitempty"`
	SmallModels      []ModelChoice        `yaml:"small_models,omitempty"`
	ToolRoundsMax    uint32               `yaml:"tool_rounds_max,omitempty"`
	ContextTokensMax uint32               `yaml:"context_tokens_max,omitempty"`
	SystemPrompt     string               `yaml:"system_prompt,omitempty"`
	AccentColor      string               `yaml:"accent_color,omitempty"`
	Server           Server               `yaml:"server,omitempty"`
	Verify           Verify               `yaml:"verify,omitempty"`
	Agents           Agents               `yaml:"agents,omitempty"`
	LSP              map[string]LSPServer `yaml:"lsp,omitempty"`
	MCP              map[string]MCPServer `yaml:"mcp,omitempty"`
	Providers        map[string]Provider  `yaml:"providers"`
}

// Agents controls which AGENTS.md instruction files Hex loads into the system
// prompt. Every field is an opt-out or an addition, so an empty agents: block
// (and no block at all) keeps the default: the configuration directory's
// AGENTS.md and the working directory's, in that order, deduplicated.
type Agents struct {
	// Disabled loads no AGENTS.md at all, including any Files listed here.
	// This is the switch for a session where the instructions are the problem.
	Disabled bool `yaml:"disabled,omitempty"`
	// SkipConfigDir ignores <config_dir>/AGENTS.md: the user-wide rules. A
	// project that pins its own instructions may not want them mixed with
	// whatever the machine happens to have configured.
	SkipConfigDir bool `yaml:"skip_config_dir,omitempty"`
	// SkipWorkDir ignores <work_dir>/AGENTS.md, keeping only the user-wide
	// file.
	SkipWorkDir bool `yaml:"skip_work_dir,omitempty"`
	// Files are extra instruction files to load after the two defaults. A
	// relative path is resolved against the working directory, so a project
	// can point at its own docs/AGENTS.md without repeating the absolute path.
	Files []string `yaml:"files,omitempty"`
}

// Verify holds the verification settings a project can pin. Everything missing
// means "the default", so an empty verify: block changes nothing.
type Verify struct {
	// Adapters enables or disables a built-in check by name: false silences
	// it for this project, true brings back one the default set leaves off.
	// The names are the ones the report uses in Report.Skipped.
	Adapters map[string]bool `yaml:"adapters,omitempty"`
	// JavaFormatJar is the google-java-format jar to run, for a machine where
	// it is not at one of the paths a project would pin.
	JavaFormatJar string `yaml:"java_format_jar,omitempty"`
	// Rules switches a heuristic rule off by name: "function-length-max",
	// "hoist-loop-invariant-if", "line-length-max". A rule is a regex over
	// lines, so a project whose language or style it reads badly can turn it
	// off without a rebuild. A check named true is the default and does
	// nothing, so a config can list its opinions either way round.
	Rules map[string]bool `yaml:"rules,omitempty"`
}

// LSPServer overrides one language server, or adds one Hex does not ship. A
// server named here that is not in the built-in table is started from Command
// and Args alone.
type LSPServer struct {
	// Command is a binary resolved per project, the same way the built-in
	// table's servers are: a project-local install wins over a global one.
	Command string   `yaml:"command,omitempty"`
	Args    []string `yaml:"args,omitempty"`
	// Home is the install directory of a server that is a directory of
	// bundles rather than a binary — jdtls is one — for a machine where it
	// sits somewhere the built-in candidates do not look.
	Home string `yaml:"home,omitempty"`
	// Extensions are the files the server is opened for, e.g. [".py"].
	Extensions []string `yaml:"extensions,omitempty"`
	// RootMarkers name the files or directories that mark a project root,
	// searched for upwards from the working directory: "tsconfig.json",
	// "pom.xml". A server started in a monorepo subdirectory indexes the whole
	// workspace only when its root is the real root, so this is what makes a
	// change in one package visible to a file in another.
	RootMarkers []string `yaml:"root_markers,omitempty"`
	// Env is extra environment for the server process, merged over Hex's own.
	Env map[string]string `yaml:"env,omitempty"`
	// InitOptions is passed to the server as initialize's initializationOptions,
	// which is where a language server's documented settings belong.
	InitOptions map[string]any `yaml:"init_options,omitempty"`
	// TimeoutMs overrides how long a cold server is given to publish, for one
	// slower than the built-in grace.
	TimeoutMs uint32 `yaml:"timeout_ms,omitempty"`
	// Disabled silences a server without deleting its entry, which is how a
	// project turns off one of the built-in servers.
	Disabled bool `yaml:"disabled,omitempty"`
}

// MCPServer is one remote Model Context Protocol server Hex may call. It is
// opt-in by definition: a server appears only when it is named here, and the
// tools it exposes are further narrowed by EnabledTools.
//
// Read-only is the config's job, not the server's. Hex has no approval step
// between a tool call and the network, so the only guarantee that a server
// cannot write is the allowlist: a tool whose name is not listed is never
// offered to the model and never dispatched.
type MCPServer struct {
	// URL is the streamable-HTTP endpoint, e.g. https://grafana-mcp.internal/mcp.
	URL string `yaml:"url"`
	// TokenEnv names the environment variable holding the bearer, for a server
	// that wants one. Empty means the server is unauthenticated, which is the
	// norm for one behind an internal network.
	TokenEnv string `yaml:"token_env,omitempty"`
	// HeaderName and HeaderEnv send the credential in a header of the server's
	// own choosing, such as an auth-proxy identity header, instead of
	// Authorization: Bearer.
	HeaderName string `yaml:"header_name,omitempty"`
	HeaderEnv  string `yaml:"header_env,omitempty"`
	// EnabledTools is the allowlist of server tools. Empty allows every tool
	// the server lists, which is right for a server that is read-only by
	// construction; a server that also writes needs the read tools named.
	EnabledTools []string `yaml:"enabled_tools,omitempty"`
	// TimeoutMs bounds one call. A query that needs minutes belongs in a
	// background job, not in the turn's path.
	TimeoutMs uint32 `yaml:"timeout_ms,omitempty"`
	// OAuth makes the server authenticate a human: Hex fetches the bearer and
	// renews it, and `hex mcp login <name>` runs the browser sign-in. Absent
	// means the credential is a static one from TokenEnv, or none at all.
	OAuth *MCPOAuth `yaml:"oauth,omitempty"`
	// Disabled silences a server without deleting its entry.
	Disabled bool `yaml:"disabled,omitempty"`
}

// MCPOAuth is one server's OAuth client. The client id and secret are named by
// environment variable rather than written here, for the same reason a
// provider key is: this file is a config, not a secret store.
type MCPOAuth struct {
	// Issuer is the authorization server Hex trusts. When TokenURL is empty
	// the endpoints are discovered from the issuer's published metadata.
	Issuer string `yaml:"issuer,omitempty"`
	// TokenURL and AuthorizationEndpoint override discovery. Both are
	// needed together: an endpoint pair stated by hand has to name where the
	// browser goes as well as where the code is exchanged.
	TokenURL              string `yaml:"token_url,omitempty"`
	AuthorizationEndpoint string `yaml:"authorization_endpoint,omitempty"`
	// ClientIDEnv and ClientSecretEnv name the variables holding the app
	// registration. The secret stays empty for a public client.
	ClientIDEnv     string   `yaml:"client_id_env,omitempty"`
	ClientSecretEnv string   `yaml:"client_secret_env,omitempty"`
	Scopes          []string `yaml:"scopes,omitempty"`
	// RedirectURI is the loopback address registered with the provider. Empty
	// defaults to Hex's usual callback on the first free port.
	RedirectURI string `yaml:"redirect_uri,omitempty"`
	// TokenCachePath overrides where the token is kept. Empty stores it under
	// the data directory, named after the server.
	TokenCachePath string `yaml:"token_cache_path,omitempty"`
}

// Server holds daemon HTTP API settings. Listen is empty by default so the
// daemon only serves the Unix socket; when set it must be a loopback address,
// never a broadcast/wildcard bind.
type Server struct {
	Listen string `yaml:"listen,omitempty"`
}

// ValidateLoopbackAddr rejects listen addresses that would expose the daemon
// API beyond the local machine (e.g. 0.0.0.0, ::, a LAN hostname).
func ValidateLoopbackAddr(addr string) error {
	trimmed := strings.TrimSpace(addr)
	if trimmed == "" {
		return nil
	}
	host, _, err := net.SplitHostPort(trimmed)
	if err != nil {
		return fmt.Errorf("config: server.listen %q is not a host:port address", trimmed)
	}
	if host == "localhost" {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("config: server.listen must bind to loopback, got %q", host)
	}
	return nil
}

func Defaults() Config {
	return Config{
		Models: []ModelChoice{
			{Provider: "llamacpp", Model: "local"},
		},
		ToolRoundsMax:    tool_rounds_default,
		ContextTokensMax: context_tokens_default,
		AccentColor:      accent_color_default,
		Providers: map[string]Provider{
			"llamacpp": {
				BaseURL:  "http://127.0.0.1:7777/v1",
				Protocol: "openai-compat",
			},
			"openai": {
				BaseURL:   "https://api.openai.com/v1",
				APIKeyEnv: "OPENAI_API_KEY",
				Protocol:  "openai-responses",
			},
			"hyper": {
				BaseURL:   "https://hyper.charm.land/v1",
				APIKeyEnv: "HYPER_API_KEY",
				Protocol:  "openai-compat",
			},
			"google": {
				BaseURL:   "https://generativelanguage.googleapis.com/v1beta/openai",
				APIKeyEnv: "GEMINI_API_KEY",
				Protocol:  "openai-compat",
			},
		},
	}
}

func Path(getenv func(string) string) (string, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if override := strings.TrimSpace(getenv("HEX_CONFIG")); override != "" {
		return override, nil
	}
	dir, err := ConfigDir(getenv)
	if err != nil {
		return "", fmt.Errorf("find user config directory: %w", err)
	}
	return filepath.Join(dir, "config.yaml"), nil
}

// ConfigDir is the directory Hex keeps its config in: <config root>/hex, where
// the root is XDG_CONFIG_HOME when set and ~/.config otherwise, on every
// platform. os.UserConfigDir is not used for the root because it sends macOS
// to ~/Library/Application Support, which would split one user's setup across
// two roots — the docs, the sandbox secret list, and the /skill lookup all
// assume ~/.config/hex everywhere.
func ConfigDir(getenv func(string) string) (string, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if dir := strings.TrimSpace(getenv("XDG_CONFIG_HOME")); dir != "" {
		return filepath.Join(dir, "hex"), nil
	}
	home := strings.TrimSpace(getenv("HOME"))
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("find user config directory: %w", err)
		}
	}
	return filepath.Join(home, ".config", "hex"), nil
}

func DataDir(getenv func(string) string) (string, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if dir := strings.TrimSpace(getenv("HEX_DATA_DIR")); dir != "" {
		return dir, nil
	}
	if dir := strings.TrimSpace(getenv("XDG_DATA_HOME")); dir != "" {
		return filepath.Join(dir, "hex"), nil
	}
	home := strings.TrimSpace(getenv("HOME"))
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("find data directory: %w", err)
		}
	}
	return filepath.Join(home, ".local", "share", "hex"), nil
}

func Load(path string) (Config, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return Defaults(), nil
	}
	if err != nil {
		return Config{}, fmt.Errorf("open config: %w", err)
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > file_bytes_max {
		return Config{}, errors.New("config must be a bounded regular file")
	}

	var parsed Config
	decoder := yaml.NewDecoder(io.LimitReader(file, file_bytes_max+1))
	decoder.KnownFields(true)
	if err := decoder.Decode(&parsed); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, fmt.Errorf("invalid config YAML: %w", err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("expected a single YAML config document")
	}

	applyDefaults(&parsed)
	if err := parsed.Validate(); err != nil {
		return Config{}, err
	}
	if err := expandProviderURLs(&parsed, os.Getenv); err != nil {
		return Config{}, err
	}
	return parsed, nil
}

// expandProviderURLs resolves ${VAR} references inside every provider's
// base_url. The endpoint a cloud provider serves is often part of its
// identity — a Vertex AI URL names the project — and a project id does not
// belong in a config file that gets copied, shared, or committed. Writing
// `${VERTEX_PROJECT}` there keeps the config portable and the value in the
// environment, and expansion happens here so every consumer (the client, the
// usage reader, the settings modal) sees one resolved URL.
//
// It runs after Validate, so validation sees the declared shape and a
// reference in a URL that could never be valid is still reported as an invalid
// URL rather than as a missing variable.
func expandProviderURLs(cfg *Config, getenv func(string) string) error {
	if getenv == nil {
		getenv = os.Getenv
	}
	for name, provider := range cfg.Providers {
		expanded, err := expandEnvRefs(provider.BaseURL, getenv)
		if err != nil {
			return fmt.Errorf("config: provider %q base_url: %w", name, err)
		}
		if expanded == provider.BaseURL {
			continue
		}
		provider.declared_base_url = provider.BaseURL
		provider.BaseURL = expanded
		cfg.Providers[name] = provider
	}
	return nil
}

// expandEnvRefs replaces ${NAME} references in text with the value of that
// environment variable. A reference to an unset variable is an error rather
// than an empty string: silently asking for the wrong endpoint is how a
// credential gets sent somewhere it does not belong.
func expandEnvRefs(text string, getenv func(string) string) (string, error) {
	if !strings.Contains(text, "${") {
		return text, nil
	}
	var builder strings.Builder
	rest := text
	for {
		open := strings.Index(rest, "${")
		if open < 0 {
			builder.WriteString(rest)
			return builder.String(), nil
		}
		builder.WriteString(rest[:open])
		rest = rest[open+2:]
		close_index := strings.Index(rest, "}")
		if close_index < 0 {
			return "", errors.New("unterminated ${ reference")
		}
		name := strings.TrimSpace(rest[:close_index])
		if name == "" {
			return "", errors.New("empty ${} reference")
		}
		value := strings.TrimSpace(getenv(name))
		if value == "" {
			return "", fmt.Errorf("$%s is not set", name)
		}
		builder.WriteString(value)
		rest = rest[close_index+1:]
	}
}

func applyDefaults(cfg *Config) {
	defaults := Defaults()
	if cfg.ToolRoundsMax == 0 {
		cfg.ToolRoundsMax = defaults.ToolRoundsMax
	}
	if cfg.ContextTokensMax == 0 {
		cfg.ContextTokensMax = defaults.ContextTokensMax
	}
	if strings.TrimSpace(cfg.AccentColor) == "" {
		cfg.AccentColor = defaults.AccentColor
	}
	if len(cfg.Providers) == 0 {
		cfg.Providers = defaults.Providers
	} else {
		applyProviderDefaults(cfg.Providers, defaults.Providers)
	}
	if len(cfg.Models) == 0 && len(cfg.Profiles) == 0 {
		cfg.Models = defaults.Models
	}
}

// applyProviderDefaults fills in the per-provider built-in settings a config
// entry left unset. A config that declares `google: {base_url: ...}` is
// describing where to reach Google, not re-declaring which env var holds its
// key or which wire protocol it speaks: dropping the whole built-in entry
// because the provider map was non-empty left api_key_env empty, so no
// credential was ever resolved and the request went out with no bearer at all.
func applyProviderDefaults(providers map[string]Provider, defaults map[string]Provider) {
	for name, provider := range providers {
		builtin, ok := defaults[name]
		if !ok {
			continue
		}
		if strings.TrimSpace(provider.APIKeyEnv) == "" && len(provider.CredentialCommand) == 0 {
			// A provider that names its own credential command is saying where
			// its bearer comes from; inheriting a key env var on top of it
			// would make it fail its own mutual-exclusion check.
			provider.APIKeyEnv = builtin.APIKeyEnv
		}
		if strings.TrimSpace(provider.Protocol) == "" {
			provider.Protocol = builtin.Protocol
		}
		if strings.TrimSpace(provider.BaseURL) == "" {
			provider.BaseURL = builtin.BaseURL
		}
		providers[name] = provider
	}
}

func (cfg Config) Validate() error {
	if len(cfg.Providers) == 0 {
		return errors.New("config: at least one provider is required")
	}
	if cfg.ToolRoundsMax > tool_rounds_max {
		return fmt.Errorf("config: tool_rounds_max exceeds %d", tool_rounds_max)
	}
	if cfg.ContextTokensMax > context_tokens_max {
		return fmt.Errorf("config: context_tokens_max exceeds %d", context_tokens_max)
	}
	if uint32(len(cfg.SystemPrompt)) > system_prompt_bytes_max {
		return fmt.Errorf("config: system_prompt exceeds %d bytes", system_prompt_bytes_max)
	}
	if err := ValidateLoopbackAddr(cfg.Server.Listen); err != nil {
		return err
	}
	for name, provider := range cfg.Providers {
		if err := validateProvider(name, provider); err != nil {
			return err
		}
	}
	if err := validateChoices("models", cfg.Models, cfg.Providers); err != nil {
		return err
	}
	if err := validateChoices("small_models", cfg.SmallModels, cfg.Providers); err != nil {
		return err
	}
	if err := cfg.validateVerify(); err != nil {
		return err
	}
	if err := cfg.validateAgents(); err != nil {
		return err
	}
	if err := cfg.validateLSP(); err != nil {
		return err
	}
	if err := cfg.validateMCP(); err != nil {
		return err
	}
	return cfg.validateProfiles()
}

// validateVerify rejects an adapter toggle that names nothing: a typo in a
// check's name would otherwise leave the check running while the config says
// it was switched off.
func (cfg Config) validateVerify() error {
	for name := range cfg.Verify.Adapters {
		if strings.TrimSpace(name) == "" {
			return errors.New("config: verify.adapters names an empty check")
		}
	}
	for name := range cfg.Verify.Rules {
		if strings.TrimSpace(name) == "" {
			return errors.New("config: verify.rules names an empty rule")
		}
		if name == rule_diff_additions_max {
			// The budget is the workflow boundary, not a style preference: a
			// project that cannot fit its blocks in a reviewable size is not a
			// project that may switch the rule that says so off.
			return errors.New(
				"config: verify.rules cannot switch off " + rule_diff_additions_max)
		}
	}
	return nil
}

// validateAgents rejects an instruction file entry that names nothing: an empty
// path would resolve to the directory itself and be silently skipped, which
// looks like the file was loaded when it was not. disabled: true alongside a
// skip flag is not an error - it is just unambiguous.
func (cfg Config) validateAgents() error {
	for _, path := range cfg.Agents.Files {
		if strings.TrimSpace(path) == "" {
			return errors.New("config: agents.files names an empty path")
		}
	}
	return nil
}

// validateLSP checks each language server entry. An entry may be as thin as
// `disabled: true` — the built-in table supplies the rest — so only a name that
// is empty and an extension that is not one are errors here. Whether an entry
// that adds a server names something to run is decided where the built-in table
// is known, not in config.
func (cfg Config) validateLSP() error {
	for name, server := range cfg.LSP {
		if strings.TrimSpace(name) == "" {
			return errors.New("config: lsp names an empty server")
		}
		for _, extension := range server.Extensions {
			if !strings.HasPrefix(extension, ".") || len(extension) < 2 {
				return fmt.Errorf(
					"config: lsp %q extension %q must look like .py", name, extension)
			}
		}
		for _, marker := range server.RootMarkers {
			if strings.TrimSpace(marker) == "" {
				return fmt.Errorf("config: lsp %q has an empty root marker", name)
			}
		}
		if server.TimeoutMs > lsp_timeout_ms_max {
			return fmt.Errorf(
				"config: lsp %q timeout_ms exceeds %d", name, lsp_timeout_ms_max)
		}
	}
	return nil
}

// validateMCP rejects a server entry that could not be connected to or whose
// allowlist names nothing, so a typo fails at load rather than as a tool that
// silently never appears. Whether the endpoint answers is decided at call time:
// an internal server that is down should not stop a session starting.
func (cfg Config) validateMCP() error {
	for name, server := range cfg.MCP {
		if strings.TrimSpace(name) == "" {
			return errors.New("config: mcp names an empty server")
		}
		parsed_url, err := url.Parse(strings.TrimSpace(server.URL))
		if err != nil || (parsed_url.Scheme != "http" && parsed_url.Scheme != "https") ||
			parsed_url.Host == "" {
			return fmt.Errorf("config: mcp %q has invalid url", name)
		}
		if server.TimeoutMs > mcp_timeout_ms_max {
			return fmt.Errorf(
				"config: mcp %q timeout_ms exceeds %d", name, mcp_timeout_ms_max)
		}
		for _, tool := range server.EnabledTools {
			if strings.TrimSpace(tool) == "" {
				return fmt.Errorf("config: mcp %q enabled_tools names an empty tool", name)
			}
		}
		if server.HeaderName != "" && server.HeaderEnv == "" {
			return fmt.Errorf("config: mcp %q header_name needs header_env", name)
		}
		if err := validateMCPOAuth(name, server); err != nil {
			return err
		}
	}
	return nil
}

// validateMCPOAuth checks the entry's auth shape: exactly one credential source,
// and an oauth block that names enough to be fetched. A server with both a
// static token and an oauth client is ambiguous about which bearer wins, so it
// is rejected at load rather than resolved by an unwritten rule.
func validateMCPOAuth(name string, server MCPServer) error {
	oauth := server.OAuth
	if oauth == nil {
		return nil
	}
	if server.TokenEnv != "" || server.HeaderName != "" {
		return fmt.Errorf(
			"config: mcp %q sets both token_env/header_name and oauth", name)
	}
	if strings.TrimSpace(oauth.ClientIDEnv) == "" {
		return fmt.Errorf("config: mcp %q oauth needs client_id_env", name)
	}
	if oauth.RedirectURI != "" {
		if _, err := parseRedirectURI(oauth.RedirectURI); err != nil {
			return fmt.Errorf("config: mcp %q oauth redirect_uri: %w", name, err)
		}
	}
	if strings.TrimSpace(oauth.Issuer) == "" &&
		(strings.TrimSpace(oauth.TokenURL) == "" ||
			strings.TrimSpace(oauth.AuthorizationEndpoint) == "") {
		return fmt.Errorf(
			"config: mcp %q oauth needs issuer, or token_url and authorization_endpoint",
			name)
	}
	for _, endpoint := range []string{oauth.Issuer, oauth.TokenURL, oauth.AuthorizationEndpoint} {
		if endpoint == "" {
			continue
		}
		parsed_url, err := url.Parse(strings.TrimSpace(endpoint))
		if err != nil || (parsed_url.Scheme != "http" && parsed_url.Scheme != "https") ||
			parsed_url.Host == "" {
			return fmt.Errorf("config: mcp %q oauth endpoint %q is invalid", name, endpoint)
		}
	}
	for _, scope := range oauth.Scopes {
		if strings.TrimSpace(scope) == "" || strings.ContainsAny(scope, " \t") {
			return fmt.Errorf("config: mcp %q oauth scope %q is invalid", name, scope)
		}
	}
	return nil
}

// parseRedirectURI accepts only a loopback redirect with an explicit port: the
// callback listener binds that address, and a non-loopback one would expose the
// authorization code to the network.
func parseRedirectURI(raw string) (string, error) {
	parsed_url, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed_url.Port() == "" {
		return "", errors.New("must be a loopback URL with an explicit port")
	}
	host := strings.TrimSpace(parsed_url.Hostname())
	ip := net.ParseIP(host)
	loopback := strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())
	if parsed_url.Scheme != "http" || !loopback {
		return "", errors.New("must be http on a loopback address")
	}
	return parsed_url.String(), nil
}

func validateProvider(name string, provider Provider) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("config: provider name cannot be empty")
	}
	parsed_url, err := url.Parse(strings.TrimSpace(provider.BaseURL))
	if err != nil || (parsed_url.Scheme != "http" && parsed_url.Scheme != "https") ||
		parsed_url.Host == "" {
		return fmt.Errorf("config: provider %q has invalid base_url", name)
	}
	valid_protocols := []string{"", "openai-compat", "openai-responses"}
	if !slices.Contains(valid_protocols, provider.Protocol) {
		return fmt.Errorf("config: provider %q has unknown protocol %q", name, provider.Protocol)
	}
	if err := validateCredentialCommand(name, provider); err != nil {
		return err
	}
	return validateUsageSpec(name, provider.Usage)
}

// validateCredentialCommand checks the command-backed credential: one source
// per provider, and a command that could actually be run. A provider with both
// a key and a command is ambiguous about which bearer wins, so it is rejected
// at load rather than resolved by an unwritten rule.
func validateCredentialCommand(name string, provider Provider) error {
	if len(provider.CredentialCommand) == 0 {
		return nil
	}
	if strings.TrimSpace(provider.APIKeyEnv) != "" {
		return fmt.Errorf(
			"config: provider %q sets both api_key_env and credential_command", name)
	}
	for _, part := range provider.CredentialCommand {
		if strings.TrimSpace(part) == "" {
			return fmt.Errorf(
				"config: provider %q credential_command has an empty argument", name)
		}
	}
	return nil
}

// validateUsageSpec rejects a usage block that could not be fetched, so a
// typo'd endpoint fails at load rather than as a silent "no balance" at the
// moment the user asks what is left.
func validateUsageSpec(name string, spec *UsageSpec) error {
	if spec == nil {
		return nil
	}
	parsed_url, err := url.Parse(strings.TrimSpace(spec.URL))
	if err != nil || (parsed_url.Scheme != "http" && parsed_url.Scheme != "https") ||
		parsed_url.Host == "" {
		return fmt.Errorf("config: provider %q usage url is invalid", name)
	}
	valid_methods := []string{"", "GET", "POST"}
	if !slices.Contains(valid_methods, strings.ToUpper(strings.TrimSpace(spec.Method))) {
		return fmt.Errorf(
			"config: provider %q usage method %q must be GET or POST", name, spec.Method)
	}
	return nil
}

func validateChoices(
	field string,
	choices []ModelChoice,
	providers map[string]Provider,
) error {
	for _, choice := range choices {
		if _, ok := providers[choice.Provider]; !ok {
			return fmt.Errorf("config: %s references unknown provider %q", field, choice.Provider)
		}
		if choice.Model == "" || uint32(len(choice.Model)) > model_name_bytes_max {
			return fmt.Errorf("config: %s has invalid model name %q", field, choice.Model)
		}
		if err := validateReasoningEffort(field, choice.ReasoningEffort); err != nil {
			return err
		}
	}
	return nil
}

func (cfg Config) ProviderAllowed(name string, hostname string) bool {
	provider, ok := cfg.Providers[name]
	if !ok {
		return false
	}
	return provider.IsAllowedOnHost(hostname)
}

// Agent roles. A profile names one model per role, and both roles may name the
// same model with different efforts.
const (
	RoleOrchestrator = "orchestrator"
	RoleSubagent     = "subagent"
)

// ReasoningEffortFor returns the effort configured for one role's provider/model
// pair, or "" when nothing names it. Precedence runs from the narrowest scope to
// the widest: the model the profile names for that role, then the profile's own
// models list, then the top-level model lists. A role never borrows the other
// role's effort, so luna can reason at high as orchestrator and low as subagent.
func (cfg Config) ReasoningEffortFor(
	profile_name string,
	role string,
	provider string,
	model string,
) string {
	target := ModelChoice{Provider: provider, Model: model}
	for _, choice := range cfg.effortScopes(profile_name, role) {
		if choice.SameModel(target) && choice.ReasoningEffort != "" {
			return choice.ReasoningEffort
		}
	}
	return ""
}

// effortScopes lists the choices a role's effort may be declared on, narrowest
// first. An unknown role contributes only the profile and global model lists.
func (cfg Config) effortScopes(profile_name string, role string) []ModelChoice {
	var scopes []ModelChoice
	if profile, ok := cfg.Profiles[profile_name]; ok {
		if role_choice, ok := profile.roleChoice(role); ok {
			scopes = append(scopes, role_choice)
		}
		scopes = append(scopes, profile.Models...)
	}
	return slices.Concat(scopes, cfg.SmallModels, cfg.Models)
}

// roleChoice reports the model a profile names for one role. A profile with no
// subagent of its own runs its orchestrator model, so that is the subagent's
// declaration too.
func (profile Profile) roleChoice(role string) (ModelChoice, bool) {
	switch role {
	case RoleOrchestrator:
		return profile.Orchestrator, true
	case RoleSubagent:
		if profile.Subagent.Spec() != "" {
			return profile.Subagent, true
		}
		return profile.Orchestrator, true
	default:
		return ModelChoice{}, false
	}
}

func (cfg Config) ResolveModel(
	hostname string,
	available func(provider string) bool,
) (ModelChoice, error) {
	return cfg.resolveFromList(cfg.Models, hostname, available)
}

func (cfg Config) ResolveSmallModel(
	hostname string,
	available func(provider string) bool,
) (ModelChoice, error) {
	if len(cfg.SmallModels) > 0 {
		if choice, err := cfg.resolveFromList(cfg.SmallModels, hostname, available); err == nil {
			return choice, nil
		}
	}
	return cfg.resolveFromList(cfg.Models, hostname, available)
}

func (cfg Config) resolveFromList(
	choices []ModelChoice,
	hostname string,
	available func(provider string) bool,
) (ModelChoice, error) {
	for _, choice := range choices {
		if !cfg.ProviderAllowed(choice.Provider, hostname) {
			continue
		}
		if available != nil && !available(choice.Provider) {
			continue
		}
		return choice, nil
	}
	return ModelChoice{}, fmt.Errorf("no allowed and available model found for host %q", hostname)
}
