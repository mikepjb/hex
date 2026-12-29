package main

import (
	"path/filepath"
	"testing"
	"time"

	"hex/internal/engine"
)

func seedSessions(t *testing.T, data_dir string, sessions []engine.Session) {
	t.Helper()
	store := engine.NewSessionStore(data_dir)
	for _, session := range sessions {
		if err := store.Save(session); err != nil {
			t.Fatal(err)
		}
	}
}

// --resume with nothing after it restores the session you were last in, and a
// prefix picks one out without anyone copying a full id.
func TestResolveResumeID(t *testing.T) {
	data_dir := t.TempDir()
	now := time.Now().UTC()
	seedSessions(t, data_dir, []engine.Session{
		{ID: "aaa111", Title: "older", UpdatedAt: now.Add(-2 * time.Hour)},
		{ID: "bbb222", Title: "newer", UpdatedAt: now.Add(-time.Minute)},
	})

	if got, err := resolveResumeID(data_dir, ""); err != nil || got != "bbb222" {
		t.Fatalf("bare --resume resolved to %q (err=%v), want the most recent bbb222", got, err)
	}
	if got, err := resolveResumeID(data_dir, "aaa"); err != nil || got != "aaa111" {
		t.Fatalf("prefix --resume resolved to %q (err=%v), want aaa111", got, err)
	}
	if got, err := resolveResumeID(data_dir, "bbb222"); err != nil || got != "bbb222" {
		t.Fatalf("exact --resume resolved to %q (err=%v), want bbb222", got, err)
	}
	if _, err := resolveResumeID(data_dir, "zzz"); err == nil {
		t.Fatal("expected an unknown prefix to fail")
	}

	if _, err := resolveResumeID(filepath.Join(t.TempDir(), "empty"), ""); err == nil {
		t.Fatal("expected an empty store to fail with a clear error")
	}
}

// Two sessions sharing a prefix must be reported, not silently guessed between.
func TestResolveResumeIDAmbiguousPrefix(t *testing.T) {
	data_dir := t.TempDir()
	now := time.Now().UTC()
	seedSessions(t, data_dir, []engine.Session{
		{ID: "abc111", UpdatedAt: now},
		{ID: "abc222", UpdatedAt: now.Add(-time.Hour)},
	})
	if _, err := resolveResumeID(data_dir, "abc"); err == nil {
		t.Fatal("expected an ambiguous prefix to be rejected")
	}
}
