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

// `hex --resume ee93d97a800ce396` once arrived at resolveResumeID as the empty
// value plus a positional argument that IsBoolFlag had detached, so the store
// was asked for a session named "true". The id may be written either as the
// flag value or as the next argument, and never both.
func TestResumeSessionArg(t *testing.T) {
	// --resume (no value, no positional) -> most recent
	if got, err := resumeSessionArg(resumeFlag{set: true}, nil); err != nil || got != "" {
		t.Fatalf("bare --resume gave %q (err=%v), want empty for most-recent", got, err)
	}
	// --resume=ee93... (value in the flag)
	value_form := resumeFlag{set: true, id: "ee93"}
	if got, err := resumeSessionArg(value_form, nil); err != nil || got != "ee93" {
		t.Fatalf("--resume=<id> gave %q (err=%v), want ee93", got, err)
	}
	// --resume ee93... (id as the next argument)
	positional_form := resumeFlag{set: true}
	if got, err := resumeSessionArg(positional_form, []string{"ee93"}); err != nil ||
		got != "ee93" {
		t.Fatalf("--resume <id> gave %q (err=%v), want ee93", got, err)
	}
	// both -> refused rather than silently using one of them
	if _, err := resumeSessionArg(resumeFlag{set: true, id: "ee93"}, []string{"ffff"}); err == nil {
		t.Fatal("expected a value plus a positional argument to be refused")
	}
	if _, err := resumeSessionArg(resumeFlag{set: true}, []string{"ee93", "ffff"}); err == nil {
		t.Fatal("expected two positional arguments to be refused")
	}
}

// A bare --resume is rewritten to --resume= before flag parses it: flag either
// detaches the following id (IsBoolFlag) or refuses the bare form outright.
func TestNormalizeResumeArgs(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"bare", []string{"--resume"}, []string{"--resume="}},
		{"bare single dash", []string{"-resume"}, []string{"--resume="}},
		{"id next", []string{"--resume", "ee93"}, []string{"--resume=", "ee93"}},
		{"value form", []string{"--resume=ee93"}, []string{"--resume=ee93"}},
		{"other flags", []string{"--profile", "work"}, []string{"--profile", "work"}},
		{
			"after terminator",
			[]string{"--", "--resume"},
			[]string{"--", "--resume"},
		},
	}
	for _, test := range cases {
		got := normalizeResumeArgs(test.in)
		if len(got) != len(test.want) {
			t.Fatalf("%s: got %v, want %v", test.name, got, test.want)
		}
		for idx := range got {
			if got[idx] != test.want[idx] {
				t.Fatalf("%s: got %v, want %v", test.name, got, test.want)
			}
		}
	}
}
