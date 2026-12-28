package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testPlayerPath(t *testing.T) string {
	t.Helper()
	return fakeMacBundle(t, t.TempDir(), "Infuse", "Infuse")
}

func fakeMacBundle(t *testing.T, dir, name, executable string) string {
	t.Helper()
	bundle := filepath.Join(dir, name+".app")
	bin := filepath.Join(bundle, "Contents", "MacOS", executable)
	if err := os.MkdirAll(filepath.Dir(bin), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("test fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	return bundle
}

func TestMacPlayerDirectories(t *testing.T) {
	system := filepath.Join(t.TempDir(), "Applications")
	user := filepath.Join(t.TempDir(), "用 户", "Applications")
	infuseApp := fakeMacBundle(t, system, "Infuse", "Infuse")
	fakeMacBundle(t, user, "Infuse", "Infuse")
	vlcApp := fakeMacBundle(t, user, "VLC", "VLC")
	mpvApp := fakeMacBundle(t, system, "mpv", "mpv")
	found := detectMacPlayers([]string{system, user}, func(context.Context, string) []string {
		t.Fatal("all players already found; no Spotlight lookup expected")
		return nil
	})
	if len(found) != 3 || found[infuse] != infuseApp ||
		found[vlc] != filepath.Join(vlcApp, "Contents", "MacOS", "VLC") ||
		found[mpv] != filepath.Join(mpvApp, "Contents", "MacOS", "mpv") {
		t.Fatalf("unexpected detected players %v", found)
	}
}

func TestInfuseLocalizedBundle(t *testing.T) {
	dir := t.TempDir()
	want := fakeMacBundle(t, filepath.Join(dir, "infuse.localized"), "infuse", "Infuse")
	found := detectMacPlayers([]string{dir}, func(context.Context, string) []string { return nil })
	if found[infuse] != want {
		t.Fatal("missing localized Infuse installation")
	}
}

func TestMacPlayerSpotlightFallback(t *testing.T) {
	dir := t.TempDir()
	vlcApp := fakeMacBundle(t, dir, "VLC", "VLC")
	other := filepath.Join(dir, "Media Apps")
	infuseApp := fakeMacBundle(t, other, "Infuse 8", "Infuse")
	trashed := fakeMacBundle(t, filepath.Join(dir, ".Trash"), "mpv", "mpv")
	calls := 0
	found := detectMacPlayers([]string{dir}, func(ctx context.Context, query string) []string {
		calls++
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 2*time.Second {
			t.Fatal("Spotlight must have a bounded deadline")
		}
		if strings.Contains(query, "org.videolan.vlc") ||
			!strings.Contains(query, "com.firecore.infuse") || !strings.Contains(query, "io.mpv") {
			t.Fatalf("unexpected query %q", query)
		}
		return []string{"Infuse.app", filepath.Join(dir, "stale.app"), trashed, infuseApp, ""}
	})
	if calls != 1 || len(found) != 2 || found[infuse] != infuseApp ||
		found[vlc] != filepath.Join(vlcApp, "Contents", "MacOS", "VLC") {
		t.Fatalf("got %v after %d lookups", found, calls)
	}
}

func TestMacPlayerRejectsInvalidBundle(t *testing.T) {
	dir := t.TempDir()
	bundle := fakeMacBundle(t, dir, "Infuse", "Infuse")
	if err := os.Chmod(filepath.Join(bundle, "Contents", "MacOS", "Infuse"), 0600); err != nil {
		t.Fatal(err)
	}
	if macPlayerPath(infuse, bundle) != "" || macPlayerPath(infuse, "Infuse.app") != "" ||
		macPlayerPath(potPlayer, bundle) != "" || macPlayerPath(vlc, bundle) != "" {
		t.Fatal("accepted a non-executable, relative or mismatched application")
	}
	if found := detectMacPlayers([]string{dir}, func(context.Context, string) []string { return nil }); len(found) != 0 {
		t.Fatalf("unavailable Spotlight should leave no false positives, got %v", found)
	}
}
