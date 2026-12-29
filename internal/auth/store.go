package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	auth_file_bytes_max int64 = 256 << 10
	auth_file_mode            = 0o600
	auth_dir_mode             = 0o700
)

type OAuthSession struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	ClientID     string    `json:"client_id,omitempty"`
	Email        string    `json:"email,omitempty"`
	ExpiresAt    time.Time `json:"expires_at"`
}

func (sess OAuthSession) Valid(now time.Time) bool {
	return strings.TrimSpace(sess.AccessToken) != "" && sess.ExpiresAt.After(now.Add(time.Minute))
}

type diskPayload struct {
	Secrets map[string]string       `json:"secrets,omitempty"`
	OAuth   map[string]OAuthSession `json:"oauth,omitempty"`
	HostID  string                  `json:"host_id,omitempty"`
}

// fileStamp identifies one version of auth.json. Every hex process holds its
// own Store, so the file is the only channel between them: a stamp mismatch is
// how this process learns that another one signed in or refreshed a token.
type fileStamp struct {
	mtime time.Time
	size  int64
}

type Store struct {
	mu         sync.RWMutex
	refresh_mu sync.Mutex
	reload_mu  sync.Mutex
	path       string
	secrets    map[string]string
	oauth      map[string]OAuthSession
	host_id    string
	stamp      fileStamp
}

func Path(config_path string, getenv func(string) string) string {
	if getenv != nil {
		if override := strings.TrimSpace(getenv("HEX_AUTH_PATH")); override != "" {
			return override
		}
	}
	return filepath.Join(filepath.Dir(config_path), "auth.json")
}

func Open(path string) (*Store, error) {
	store := &Store{
		path:    path,
		secrets: make(map[string]string),
		oauth:   make(map[string]OAuthSession),
	}
	raw, exists, err := readBoundedRegularFile(path, auth_file_bytes_max)
	if err != nil {
		return nil, err
	}
	if !exists || len(strings.TrimSpace(string(raw))) == 0 {
		return store, nil
	}
	var decoded diskPayload
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, fmt.Errorf("parse auth store: %w", err)
	}
	if decoded.Secrets != nil {
		store.secrets = decoded.Secrets
	}
	if decoded.OAuth != nil {
		store.oauth = decoded.OAuth
	}
	store.host_id = decoded.HostID
	store.stamp = statStamp(path)
	return store, nil
}

// statStamp reads the file's current version. A stat failure is reported as
// the zero stamp, which never matches a saved one, so the next reload reads
// the file again.
func statStamp(path string) fileStamp {
	info, err := os.Stat(path)
	if err != nil {
		return fileStamp{}
	}
	return fileStamp{mtime: info.ModTime(), size: info.Size()}
}

// ReloadIfChanged re-reads auth.json when another process has replaced it
// since this store last read or wrote it. Two hex sessions share one file and
// one snapshot each used to go stale the moment the other side signed in or
// rotated a refresh token, which left the long-running session refreshing with
// a token its sibling had already spent. It also means a sign-in done in a
// terminal reaches a session that was already running.
func (store *Store) ReloadIfChanged() {
	if store.path == "" {
		return
	}
	store.reload_mu.Lock()
	defer store.reload_mu.Unlock()
	current := statStamp(store.path)
	store.mu.RLock()
	unchanged := store.stamp == current
	store.mu.RUnlock()
	if unchanged {
		return
	}
	raw, exists, err := readBoundedRegularFile(store.path, auth_file_bytes_max)
	if err != nil {
		return
	}
	if !exists || len(strings.TrimSpace(string(raw))) == 0 {
		return
	}
	var decoded diskPayload
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return
	}
	store.mu.Lock()
	if decoded.Secrets != nil {
		store.secrets = mergeSecrets(store.secrets, decoded.Secrets)
	}
	for provider, sess := range decoded.OAuth {
		// The disk copy wins: it is either a sign-in this process never saw
		// or a refresh that another process already persisted.
		if sess.AccessToken != "" {
			store.oauth[provider] = sess
		}
	}
	if store.host_id == "" {
		store.host_id = decoded.HostID
	}
	store.mu.Unlock()
	store.setStamp(current)
}

// mergeSecrets unions the in-memory API keys with the ones on disk. A key only
// this process knows is a set that has not been saved yet, so it is kept
// rather than dropped.
func mergeSecrets(memory map[string]string, disk map[string]string) map[string]string {
	merged := make(map[string]string, len(memory)+len(disk))
	for provider, secret := range disk {
		merged[provider] = secret
	}
	for provider, secret := range memory {
		if _, ok := merged[provider]; !ok {
			merged[provider] = secret
		}
	}
	return merged
}

func (store *Store) setStamp(stamp fileStamp) {
	store.mu.Lock()
	store.stamp = stamp
	store.mu.Unlock()
}

func (store *Store) String() string   { return "[REDACTED]" }
func (store *Store) GoString() string { return "[REDACTED]" }

func (store *Store) Save() error {
	// Merge in whatever another process wrote before overwriting: two sessions
	// share one auth.json, and a snapshot taken at startup would otherwise
	// delete the provider the other session signed in or refreshed.
	store.ReloadIfChanged()

	store.mu.RLock()
	snap := diskPayload{
		Secrets: make(map[string]string, len(store.secrets)),
		OAuth:   make(map[string]OAuthSession, len(store.oauth)),
		HostID:  store.host_id,
	}
	for provider, secret := range store.secrets {
		snap.Secrets[provider] = secret
	}
	for provider, sess := range store.oauth {
		snap.OAuth[provider] = sess
	}
	store.mu.RUnlock()

	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal auth store: %w", err)
	}
	if err := writeFileAtomic(store.path, raw, auth_file_mode); err != nil {
		return err
	}
	store.setStamp(statStamp(store.path))
	return nil
}

func (store *Store) Set(provider string, secret string) error {
	name := strings.TrimSpace(provider)
	value := strings.TrimSpace(secret)
	if name == "" || value == "" {
		return errors.New("provider and secret must be non-empty")
	}
	store.mu.Lock()
	store.secrets[name] = value
	store.mu.Unlock()
	return nil
}

func (store *Store) Delete(provider string) {
	name := strings.TrimSpace(provider)
	store.mu.Lock()
	delete(store.secrets, name)
	delete(store.oauth, name)
	store.mu.Unlock()
}

func (store *Store) SetOAuth(provider string, session OAuthSession) error {
	name := strings.TrimSpace(provider)
	if name == "" || strings.TrimSpace(session.AccessToken) == "" {
		return errors.New("provider and access token must be non-empty")
	}
	store.mu.Lock()
	store.oauth[name] = session
	store.mu.Unlock()
	return nil
}

// HostID returns this machine's agent host identity, minting and remembering
// one on first use. The authorization server identifies an agent host by a
// urn:uuid that has to outlive the process, so it is stored beside the
// tokens in auth.json; the caller's Save persists a freshly minted one.
func (store *Store) HostID() string {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.host_id == "" {
		store.host_id = "urn:uuid:" + randomUUID()
	}
	return store.host_id
}

func (store *Store) GetOAuth(provider string) (OAuthSession, bool) {
	store.mu.RLock()
	defer store.mu.RUnlock()
	sess, ok := store.oauth[strings.TrimSpace(provider)]
	return sess, ok
}

func (store *Store) Providers() []string {
	store.mu.RLock()
	defer store.mu.RUnlock()
	seen := make(map[string]bool, len(store.secrets)+len(store.oauth))
	for name := range store.secrets {
		seen[name] = true
	}
	for name := range store.oauth {
		seen[name] = true
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (store *Store) Status(provider string, env_var string, getenv func(string) string) string {
	store.mu.RLock()
	_, has_oauth := store.oauth[provider]
	_, has_key := store.secrets[provider]
	store.mu.RUnlock()

	if has_oauth {
		return "oauth"
	}
	if has_key {
		return "api_key"
	}
	if env_var != "" {
		if getenv == nil {
			getenv = os.Getenv
		}
		if strings.TrimSpace(getenv(env_var)) != "" {
			return "env"
		}
	}
	return "none"
}

func (store *Store) Resolve(
	provider string,
	env_var string,
	getenv func(string) string,
) (string, bool) {
	store.ReloadIfChanged()
	store.mu.RLock()
	secret, ok := store.secrets[provider]
	store.mu.RUnlock()
	if ok && secret != "" {
		return secret, true
	}
	if env_var != "" {
		if getenv == nil {
			getenv = os.Getenv
		}
		if env_val := strings.TrimSpace(getenv(env_var)); env_val != "" {
			return env_val, true
		}
	}
	return "", false
}

func (store *Store) ResolveBearer(
	ctx context.Context,
	provider string,
	env_var string,
	getenv func(string) string,
) (string, bool) {
	store.ReloadIfChanged()
	if sess, ok := store.GetOAuth(provider); ok {
		if sess.Valid(time.Now().UTC()) {
			return sess.AccessToken, true
		}
		if refreshed, err := refreshProviderSession(ctx, provider, sess); err == nil {
			store.persistOAuth(provider, refreshed)
			return refreshed.AccessToken, true
		}
	}
	return store.Resolve(provider, env_var, getenv)
}

// RefreshBearer forces a refresh of the provider's OAuth session and returns
// the new access token. It exists for the mid-session 401: the token Hex
// resolved at session start has expired, so the caller needs a fresh one
// without waiting for the expiry it tracks locally to elapse. stale is the
// token that was rejected; if the store already moved past it, another
// goroutine refreshed first and its token is returned as-is.
func (store *Store) RefreshBearer(
	ctx context.Context,
	provider string,
	stale string,
) (string, bool) {
	store.refresh_mu.Lock()
	defer store.refresh_mu.Unlock()
	// Reload first: the sibling session may already have refreshed, and the
	// refresh token this process holds would then be the spent one.
	store.ReloadIfChanged()
	sess, ok := store.GetOAuth(provider)
	if !ok {
		return "", false
	}
	if sess.AccessToken != stale {
		return sess.AccessToken, true
	}
	refreshed, err := refreshProviderSession(ctx, provider, sess)
	if err != nil {
		return "", false
	}
	store.persistOAuth(provider, refreshed)
	return refreshed.AccessToken, true
}

func (store *Store) persistOAuth(provider string, session OAuthSession) {
	if err := store.SetOAuth(provider, session); err != nil {
		return
	}
	_ = store.Save()
}

func readBoundedRegularFile(path string, bytes_max int64) ([]byte, bool, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("open auth store: %w", err)
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > bytes_max {
		return nil, false, errors.New("auth store must be a bounded regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, bytes_max+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(data)) > bytes_max {
		return nil, false, errors.New("auth store exceeded maximum file size")
	}
	return data, true, nil
}

func writeFileAtomic(target_path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(target_path)
	if err := os.MkdirAll(dir, auth_dir_mode); err != nil {
		return fmt.Errorf("create directory %q: %w", dir, err)
	}
	temp, err := os.CreateTemp(dir, ".hex-auth-*")
	if err != nil {
		return err
	}
	temp_name := temp.Name()
	success := false
	defer func() {
		if !success {
			_ = os.Remove(temp_name)
		}
	}()
	if err := temp.Chmod(mode); err != nil {
		_ = temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(temp_name, target_path); err != nil {
		return err
	}
	success = true
	return nil
}
