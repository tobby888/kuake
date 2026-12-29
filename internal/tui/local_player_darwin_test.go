package tui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestMacCachedVideoAppHandoff(t *testing.T) {
	dir := t.TempDir()
	video := filepath.Join(dir, "Application Support", "正片 #1 & 50%.mkv")
	for _, key := range []string{"QUARK_COOKIE", "QUARKDAV_USER", "QUARKDAV_PASSWORD"} {
		t.Setenv(key, "do-not-inherit")
	}
	for _, id := range []int{infuse, vlc, mpv} {
		bundle := fakeMacBundle(t, dir, playerNames[id]+" 测试", macBundles[id].executable)
		target := resolvePlayerPath(id, bundle)
		cmd := macOpenCommand(id, target, video)
		if cmd == nil || !slices.Equal(cmd.Args, []string{"/usr/bin/open", "-a", bundle, video}) {
			t.Fatalf("wrong document handoff for %s: %v", playerNames[id], cmd)
		}
		if strings.Contains(strings.Join(cmd.Env, "\n"), "do-not-inherit") {
			t.Fatal("service credentials sent to Launch Services")
		}
		if id != infuse && macOpenCommand(id, target, "http://127.0.0.1/movie.mp4") != nil {
			t.Fatal("changed the direct streaming command")
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if macOpenCommand(vlc, exe, video) != nil {
		t.Fatal("treated a standalone executable as an app bundle")
	}
}
