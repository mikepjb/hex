package provider

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// CommandCredential resolves a bearer by running a command, for providers whose
// credential is not a key Hex can hold: Vertex AI authenticates with a Google
// Cloud access token, and the supported way to get one is
// `gcloud auth print-access-token` against the machine's own application
// default credentials. Hex never sees the user's Google account, which is the
// point — there is no key to copy, rotate, or leak.
//
// The token is cached for token_ttl and re-fetched on the way through once it
// has expired, so the per-request cost is a cache hit rather than a `gcloud`
// invocation. A 401 bypasses the cache: the provider refused the token, so
// holding it longer would only repeat the failure.
type CommandCredential struct {
	command []string
	ttl     time.Duration
	// now is injectable so a test can age the cache without sleeping.
	now func() time.Time

	mu         sync.Mutex
	token      string
	fetched_at time.Time
}

// token_ttl_default is how long a fetched token is reused. Google's access
// tokens last an hour; five minutes keeps a long session from paying a second
// `gcloud` start per hour of work while staying far short of the expiry, so a
// token is re-read well before it can go stale mid-request.
const token_ttl_default time.Duration = 5 * time.Minute

// token_command_timeout_ms bounds one credential fetch. `gcloud` can hang
// behind a browser prompt or a metadata server that never answers, and a
// credential lookup that hangs is worse than one that fails.
const token_command_timeout_ms uint32 = 10_000

// command_output_bytes_max caps the command's stdout: a token is a few
// kilobytes at most, so anything past this is not a token.
const command_output_bytes_max int = 64 << 10

// NewCommandCredential builds a credential source from the provider's
// configured command. An empty command yields a source that resolves nothing,
// which is the same shape as a missing API key: the request goes out
// unauthenticated and the provider's 401 is the error.
func NewCommandCredential(command []string) *CommandCredential {
	trimmed := make([]string, 0, len(command))
	for _, part := range command {
		trimmed = append(trimmed, strings.TrimSpace(part))
	}
	return &CommandCredential{
		command: trimmed,
		ttl:     token_ttl_default,
		now:     time.Now,
	}
}

// Token returns the cached token, or runs the command for a fresh one. rejected
// names the bearer the provider refused; a match means the cache is wrong and
// the next fetch must go to the command again.
func (cred *CommandCredential) Token(ctx context.Context, rejected string) string {
	if len(cred.command) == 0 {
		return ""
	}
	cred.mu.Lock()
	defer cred.mu.Unlock()
	if cred.fresh() && cred.token != rejected {
		return cred.token
	}
	token, err := cred.fetch(ctx)
	if err != nil {
		// A failed fetch keeps the previous token: a stale bearer the provider
		// may still accept beats no bearer at all, and the caller's request
		// reports the real error if it does not.
		return cred.token
	}
	cred.token = token
	cred.fetched_at = cred.now()
	return cred.token
}

// fresh reports whether the cached token may be reused. The caller holds the
// mutex.
func (cred *CommandCredential) fresh() bool {
	if cred.token == "" {
		return false
	}
	return cred.now().Sub(cred.fetched_at) < cred.ttl
}

// fetch runs the command and returns its stdout as the bearer. The command's
// own stderr is deliberately not included in the error: `gcloud` writes the
// user's project and account names there, and the error ends up in a
// transcript.
func (cred *CommandCredential) fetch(ctx context.Context) (string, error) {
	timeout := time.Duration(token_command_timeout_ms) * time.Millisecond
	run_ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(run_ctx, cred.command[0], cred.command[1:]...)
	stdout, err := cmd.Output()
	if err != nil {
		return "", errors.New("credential command failed")
	}
	if len(stdout) > command_output_bytes_max {
		return "", errors.New("credential command output exceeds size limit")
	}
	token := strings.TrimSpace(string(stdout))
	if token == "" {
		return "", errors.New("credential command printed no token")
	}
	return token, nil
}
