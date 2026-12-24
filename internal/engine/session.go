package engine

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	session_dir_mode  = 0o700
	session_file_mode = 0o600
	session_id_bytes  = 8
)

type SessionStore struct {
	dir string
}

func NewSessionStore(data_dir string) *SessionStore {
	return &SessionStore{dir: filepath.Join(data_dir, "sessions")}
}

func NewSessionID() string {
	buf := make([]byte, session_id_bytes)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return fmt.Sprintf("sess-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

func (store *SessionStore) Save(session Session) error {
	if err := validateSessionID(session.ID); err != nil {
		return err
	}
	data, err := json.MarshalIndent(session, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal session: %w", err)
	}
	target := filepath.Join(store.dir, session.ID+".json")
	return writeFileAtomic(target, data, session_file_mode)
}

func (store *SessionStore) Load(session_id string) (Session, error) {
	if err := validateSessionID(session_id); err != nil {
		return Session{}, err
	}
	target := filepath.Join(store.dir, session_id+".json")
	file, err := os.Open(target)
	if err != nil {
		return Session{}, fmt.Errorf("open session %q: %w", session_id, err)
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > session_file_bytes_max {
		return Session{}, errors.New("session file must be a bounded regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(file, session_file_bytes_max+1))
	if err != nil {
		return Session{}, err
	}
	if int64(len(raw)) > session_file_bytes_max {
		return Session{}, errors.New("session file exceeded size limit")
	}
	var session Session
	if err := json.Unmarshal(raw, &session); err != nil {
		return Session{}, fmt.Errorf("decode session %q: %w", session_id, err)
	}
	return session, nil
}

func (store *SessionStore) List() ([]SessionMeta, error) {
	entries, err := os.ReadDir(store.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var list []SessionMeta
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		session, load_err := store.Load(id)
		if load_err != nil {
			continue
		}
		list = append(list, SessionMeta{
			ID:        session.ID,
			Title:     session.Title,
			Provider:  session.Provider,
			Model:     session.Model,
			UpdatedAt: session.UpdatedAt,
			Entries:   uint32(len(session.Entries)),
		})
	}
	sort.Slice(list, func(left int, right int) bool {
		return list[left].UpdatedAt.After(list[right].UpdatedAt)
	})
	return list, nil
}

func (store *SessionStore) Delete(session_id string) error {
	if err := validateSessionID(session_id); err != nil {
		return err
	}
	target := filepath.Join(store.dir, session_id+".json")
	if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func validateSessionID(id string) error {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" || len(trimmed) > 64 {
		return errors.New("invalid session ID length")
	}
	for _, char := range trimmed {
		is_alpha := (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z')
		is_digit := char >= '0' && char <= '9'
		if !is_alpha && !is_digit && char != '-' && char != '_' {
			return fmt.Errorf("invalid character in session ID %q", id)
		}
	}
	return nil
}

func writeFileAtomic(target_path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(target_path)
	if err := os.MkdirAll(dir, session_dir_mode); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, ".hex-sess-*")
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
