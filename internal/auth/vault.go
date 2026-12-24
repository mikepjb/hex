package auth

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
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

	"golang.org/x/crypto/argon2"
)

const (
	envelope_version_v1    uint32 = 1
	vault_file_bytes_max   int64  = 256 << 10
	kdf_time_default       uint32 = 3
	kdf_memory_kib_default uint32 = 64 * 1024
	kdf_threads_default    uint8  = 4
	kdf_time_max           uint32 = 16
	kdf_memory_kib_max     uint32 = 512 * 1024
	kdf_threads_max        uint8  = 16
	salt_bytes_len         uint32 = 16
	key_bytes_len          uint32 = 32
	vault_file_mode               = 0o600
	vault_dir_mode                = 0o700
)

var (
	ErrVaultLocked       = errors.New("auth vault is locked")
	ErrEmptyPassphrase   = errors.New("passphrase cannot be empty")
	ErrInvalidPassphrase = errors.New("invalid passphrase or corrupted auth vault")
)

type KDFParams struct {
	Time      uint32
	MemoryKiB uint32
	Threads   uint8
}

func DefaultKDFParams() KDFParams {
	return KDFParams{
		Time:      kdf_time_default,
		MemoryKiB: kdf_memory_kib_default,
		Threads:   kdf_threads_default,
	}
}

type envelope struct {
	Version    uint32 `json:"version"`
	KDF        string `json:"kdf"`
	Time       uint32 `json:"time"`
	MemoryKiB  uint32 `json:"memory_kib"`
	Threads    uint8  `json:"threads"`
	Salt       string `json:"salt"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

type OAuthSession struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	ClientID     string    `json:"client_id,omitempty"`
	HostID       string    `json:"host_id,omitempty"`
	Email        string    `json:"email,omitempty"`
	ExpiresAt    time.Time `json:"expires_at"`
}

func (sess OAuthSession) Valid(now time.Time) bool {
	return strings.TrimSpace(sess.AccessToken) != "" && sess.ExpiresAt.After(now.Add(time.Minute))
}

type payload struct {
	Secrets map[string]string       `json:"secrets,omitempty"`
	OAuth   map[string]OAuthSession `json:"oauth,omitempty"`
}

type Vault struct {
	mu       sync.RWMutex
	path     string
	params   KDFParams
	unlocked bool
	secrets  map[string]string
	oauth    map[string]OAuthSession
}

func Path(config_path string, getenv func(string) string) string {
	if getenv != nil {
		if override := strings.TrimSpace(getenv("HEX_AUTH_PATH")); override != "" {
			return override
		}
	}
	return filepath.Join(filepath.Dir(config_path), "auth.enc")
}

func NewVault(path string) *Vault {
	return &Vault{
		path:    path,
		params:  DefaultKDFParams(),
		secrets: make(map[string]string),
		oauth:   make(map[string]OAuthSession),
	}
}

func (vault *Vault) String() string   { return "[REDACTED]" }
func (vault *Vault) GoString() string { return "[REDACTED]" }

func (vault *Vault) Exists() bool {
	info, err := os.Stat(vault.path)
	return err == nil && info.Mode().IsRegular()
}

func (vault *Vault) IsUnlocked() bool {
	vault.mu.RLock()
	defer vault.mu.RUnlock()
	return vault.unlocked
}

func (vault *Vault) Lock() {
	vault.mu.Lock()
	defer vault.mu.Unlock()
	clear(vault.secrets)
	clear(vault.oauth)
	vault.secrets = make(map[string]string)
	vault.oauth = make(map[string]OAuthSession)
	vault.unlocked = false
}

func (vault *Vault) Unlock(passphrase []byte) error {
	if len(passphrase) == 0 {
		return ErrEmptyPassphrase
	}
	raw, exists, err := readBoundedRegularFile(vault.path, vault_file_bytes_max)
	if err != nil {
		return err
	}
	if !exists {
		vault.mu.Lock()
		vault.secrets = make(map[string]string)
		vault.oauth = make(map[string]OAuthSession)
		vault.unlocked = true
		vault.mu.Unlock()
		return nil
	}
	decoded, err := decryptEnvelope(raw, passphrase)
	if err != nil {
		return err
	}

	vault.mu.Lock()
	vault.secrets = decoded.Secrets
	vault.oauth = decoded.OAuth
	vault.unlocked = true
	vault.mu.Unlock()
	return nil
}

func (vault *Vault) Save(passphrase []byte) error {
	if len(passphrase) == 0 {
		return ErrEmptyPassphrase
	}
	vault.mu.RLock()
	if !vault.unlocked {
		vault.mu.RUnlock()
		return ErrVaultLocked
	}
	snap := payload{
		Secrets: make(map[string]string, len(vault.secrets)),
		OAuth:   make(map[string]OAuthSession, len(vault.oauth)),
	}
	for provider, secret := range vault.secrets {
		snap.Secrets[provider] = secret
	}
	for provider, sess := range vault.oauth {
		snap.OAuth[provider] = sess
	}
	params := vault.params
	vault.mu.RUnlock()

	raw, err := encryptEnvelope(snap, passphrase, params)
	if err != nil {
		return err
	}
	return writeFileAtomic(vault.path, raw, vault_file_mode)
}

func (vault *Vault) SetOAuth(provider string, session OAuthSession) error {
	name := strings.TrimSpace(provider)
	if name == "" || strings.TrimSpace(session.AccessToken) == "" {
		return errors.New("provider and access token must be non-empty")
	}
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if !vault.unlocked {
		return ErrVaultLocked
	}
	vault.oauth[name] = session
	return nil
}

func (vault *Vault) GetOAuth(provider string) (OAuthSession, bool) {
	vault.mu.RLock()
	defer vault.mu.RUnlock()
	if !vault.unlocked {
		return OAuthSession{}, false
	}
	sess, ok := vault.oauth[strings.TrimSpace(provider)]
	return sess, ok
}

func (vault *Vault) Status(provider string, env_var string, getenv func(string) string) string {
	vault.mu.RLock()
	unlocked := vault.unlocked
	_, has_oauth := vault.oauth[provider]
	_, has_key := vault.secrets[provider]
	vault.mu.RUnlock()

	if unlocked && has_oauth {
		return "oauth"
	}
	if unlocked && has_key {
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
	if !unlocked && vault.Exists() {
		return "vault_locked"
	}
	return "none"
}

func (vault *Vault) ResolveBearer(
	ctx context.Context,
	provider string,
	env_var string,
	getenv func(string) string,
) (string, bool) {
	if sess, ok := vault.GetOAuth(provider); ok {
		if sess.Valid(time.Now().UTC()) {
			return sess.AccessToken, true
		}
		if refreshed, err := refreshProviderSession(ctx, provider, sess); err == nil {
			_ = vault.SetOAuth(provider, refreshed)
			return refreshed.AccessToken, true
		}
	}
	return vault.Resolve(provider, env_var, getenv)
}

func (vault *Vault) Set(provider string, secret string) error {
	name := strings.TrimSpace(provider)
	value := strings.TrimSpace(secret)
	if name == "" || value == "" {
		return errors.New("provider and secret must be non-empty")
	}
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if !vault.unlocked {
		return ErrVaultLocked
	}
	vault.secrets[name] = value
	return nil
}

func (vault *Vault) Delete(provider string) error {
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if !vault.unlocked {
		return ErrVaultLocked
	}
	delete(vault.secrets, strings.TrimSpace(provider))
	return nil
}

func (vault *Vault) Providers() []string {
	vault.mu.RLock()
	defer vault.mu.RUnlock()
	if !vault.unlocked {
		return nil
	}
	names := make([]string, 0, len(vault.secrets))
	for name := range vault.secrets {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (vault *Vault) Resolve(
	provider string,
	env_var string,
	getenv func(string) string,
) (string, bool) {
	vault.mu.RLock()
	if vault.unlocked {
		if secret, ok := vault.secrets[provider]; ok && secret != "" {
			vault.mu.RUnlock()
			return secret, true
		}
	}
	vault.mu.RUnlock()

	if env_var != "" {
		if getenv == nil {
			getenv = os.Getenv
		}
		if secret := strings.TrimSpace(getenv(env_var)); secret != "" {
			return secret, true
		}
	}
	return "", false
}

func encryptEnvelope(
	data payload,
	passphrase []byte,
	params KDFParams,
) ([]byte, error) {
	plaintext, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("marshal auth payload: %w", err)
	}
	defer clear(plaintext)

	salt := make([]byte, salt_bytes_len)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return nil, fmt.Errorf("generate salt: %w", err)
	}

	key := argon2.IDKey(
		passphrase,
		salt,
		params.Time,
		params.MemoryKiB,
		params.Threads,
		key_bytes_len,
	)
	defer clear(key)

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("generate nonce: %w", err)
	}
	ciphertext := aead.Seal(nil, nonce, plaintext, nil)

	env := envelope{
		Version:    envelope_version_v1,
		KDF:        "argon2id",
		Time:       params.Time,
		MemoryKiB:  params.MemoryKiB,
		Threads:    params.Threads,
		Salt:       base64.StdEncoding.EncodeToString(salt),
		Nonce:      base64.StdEncoding.EncodeToString(nonce),
		Ciphertext: base64.StdEncoding.EncodeToString(ciphertext),
	}
	return json.MarshalIndent(env, "", "  ")
}

func decryptEnvelope(raw []byte, passphrase []byte) (payload, error) {
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return payload{}, fmt.Errorf("parse auth envelope: %w", err)
	}
	if err := validateEnvelope(env); err != nil {
		return payload{}, err
	}
	salt, err := base64.StdEncoding.DecodeString(env.Salt)
	if err != nil {
		return payload{}, ErrInvalidPassphrase
	}
	nonce, err := base64.StdEncoding.DecodeString(env.Nonce)
	if err != nil {
		return payload{}, ErrInvalidPassphrase
	}
	ciphertext, err := base64.StdEncoding.DecodeString(env.Ciphertext)
	if err != nil {
		return payload{}, ErrInvalidPassphrase
	}

	key := argon2.IDKey(passphrase, salt, env.Time, env.MemoryKiB, env.Threads, key_bytes_len)
	defer clear(key)

	block, err := aes.NewCipher(key)
	if err != nil {
		return payload{}, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return payload{}, err
	}
	if len(nonce) != aead.NonceSize() {
		return payload{}, ErrInvalidPassphrase
	}
	plaintext, err := aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return payload{}, ErrInvalidPassphrase
	}
	defer clear(plaintext)

	var decoded payload
	if err := json.Unmarshal(plaintext, &decoded); err != nil {
		return payload{}, fmt.Errorf("decode auth payload: %w", err)
	}
	if decoded.Secrets == nil {
		decoded.Secrets = make(map[string]string)
	}
	if decoded.OAuth == nil {
		decoded.OAuth = make(map[string]OAuthSession)
	}
	return decoded, nil
}

func validateEnvelope(env envelope) error {
	if env.Version != envelope_version_v1 || env.KDF != "argon2id" {
		return errors.New("unsupported auth vault version or KDF")
	}
	if env.Time == 0 || env.Time > kdf_time_max {
		return errors.New("auth vault KDF time out of bounds")
	}
	if env.MemoryKiB == 0 || env.MemoryKiB > kdf_memory_kib_max {
		return errors.New("auth vault KDF memory out of bounds")
	}
	if env.Threads == 0 || env.Threads > kdf_threads_max {
		return errors.New("auth vault KDF threads out of bounds")
	}
	return nil
}

func readBoundedRegularFile(path string, bytes_max int64) ([]byte, bool, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("open auth vault: %w", err)
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > bytes_max {
		return nil, false, errors.New("auth vault must be a bounded regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, bytes_max+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(data)) > bytes_max {
		return nil, false, errors.New("auth vault exceeded maximum file size")
	}
	return data, true, nil
}

func writeFileAtomic(target_path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(target_path)
	if err := os.MkdirAll(dir, vault_dir_mode); err != nil {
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
