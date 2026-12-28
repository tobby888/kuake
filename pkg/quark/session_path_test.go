package quark

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveSessionPathKeepsWritablePreferred(t *testing.T) {
	preferred := filepath.Join(t.TempDir(), "quarkdav", "session.json")
	if got := ResolveSessionPath(preferred); got != preferred {
		t.Fatalf("ResolveSessionPath(%q)=%q", preferred, got)
	}
}

func TestResolveSessionPathFallsBackWhenPreferredUnavailable(t *testing.T) {
	root := t.TempDir()
	// A regular file where a directory is required makes the preferred path
	// unwritable on every platform, without relying on chmod semantics.
	blockedParent := filepath.Join(root, "blocked")
	if err := os.WriteFile(blockedParent, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	preferred := filepath.Join(blockedParent, "session.json")
	fallback := filepath.Join(root, "low", "quarkdav", "session.json")
	t.Setenv("QUARKDAV_SESSION_FALLBACK", fallback)
	if got := ResolveSessionPath(preferred); got != fallback {
		t.Fatalf("ResolveSessionPath(%q)=%q want fallback %q", preferred, got, fallback)
	}
	if _, err := os.Stat(filepath.Dir(fallback)); err != nil {
		t.Fatalf("fallback directory was not created: %v", err)
	}
}
