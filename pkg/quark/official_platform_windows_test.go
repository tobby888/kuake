//go:build windows

package quark

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func writeRegular(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSelectOfficialWindowsExecutablePrefersHighestCompleteVersion(t *testing.T) {
	root := t.TempDir()
	writeRegular(t, filepath.Join(root, "7.7.5.1119", "quark.exe"))
	writeRegular(t, filepath.Join(root, "7.7.5.1119", "resources", "app.asar"))
	writeRegular(t, filepath.Join(root, "7.7.10.2", "quark.exe"))
	writeRegular(t, filepath.Join(root, "7.7.10.2", "resources", "app.asar"))
	// Incomplete or non-version directories must not win.
	writeRegular(t, filepath.Join(root, "7.8.0.1", "quark.exe"))
	writeRegular(t, filepath.Join(root, "7.7.99.1", "resources", "app.asar"))
	writeRegular(t, filepath.Join(root, "beta", "quark.exe"))
	writeRegular(t, filepath.Join(root, "beta", "resources", "app.asar"))

	want := filepath.Join(root, "7.7.10.2", "quark.exe")
	if got := selectOfficialWindowsExecutable(root); got != want {
		t.Fatalf("selected executable = %q, want %q", got, want)
	}
}

func TestSelectOfficialWindowsExecutableSupportsFlatLayoutAndEmptyRoot(t *testing.T) {
	root := t.TempDir()
	if got := selectOfficialWindowsExecutable(root); got != "" {
		t.Fatalf("empty root selected %q", got)
	}
	writeRegular(t, filepath.Join(root, "quark.exe"))
	writeRegular(t, filepath.Join(root, "resources", "app.asar"))
	want := filepath.Join(root, "quark.exe")
	if got := selectOfficialWindowsExecutable(root); got != want {
		t.Fatalf("flat layout selected %q, want %q", got, want)
	}
}

func TestOfficialClientExecutableHonorsOverrideAndRejectsMissing(t *testing.T) {
	root := t.TempDir()
	exe := filepath.Join(root, "custom-quark.exe")
	writeRegular(t, exe)
	t.Setenv(officialWindowsExecutableEnv, exe)
	got, err := officialClientExecutable()
	if err != nil || got != exe {
		t.Fatalf("override executable = %q, %v; want %q", got, err, exe)
	}

	missing := filepath.Join(root, "missing.exe")
	t.Setenv(officialWindowsExecutableEnv, missing)
	if _, err := officialClientExecutable(); !errors.Is(err, ErrOfficialLoginUnavailable) {
		t.Fatalf("missing override error = %v, want ErrOfficialLoginUnavailable", err)
	}
}
