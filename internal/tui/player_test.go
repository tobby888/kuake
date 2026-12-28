package tui

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kuake/quarkdav/pkg/quark"
)

// Run this test binary as a substitute player so the test checks Windows
// argument quoting and environment inheritance without opening a media app.
func TestMain(m *testing.M) {
	if output := os.Getenv("QUARKDAV_TEST_PLAYER_CAPTURE"); output != "" {
		if len(os.Args) != 2 || os.Getenv("QUARK_COOKIE") != "" || os.Getenv("QUARKDAV_USER") != "" || os.Getenv("QUARKDAV_PASSWORD") != "" {
			os.Exit(2)
		}
		f, err := os.OpenFile(output, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if err != nil {
			os.Exit(3)
		}
		_, err = f.WriteString(os.Args[1])
		if f.Close() != nil || err != nil {
			os.Exit(4)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func capturedPlayerArg(t *testing.T, capture string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(capture); err == nil && len(data) > 0 {
			return string(data)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("player did not receive an isolated argument and clean environment")
	return ""
}

func TestPlayerLaunchAndImport(t *testing.T) {
	m, _ := uiFixture(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m.page = files
	m.player = vlc
	m.applyDetection(detectedPlayers{vlc: exe})
	m.client = quark.NewClient(nil, quark.Options{})
	m.server = &server{Server: &http.Server{Addr: "127.0.0.1:8888"}}
	m.browser = browser{loaded: true, trail: []folder{{"1", "movie night"}}, items: []quark.FileItem{{FileName: "1 #2.mkv"}}}
	m.session = filepath.Join(t.TempDir(), "files with spaces", "session.json")
	for _, key := range []string{"QUARK_COOKIE", "QUARKDAV_USER", "QUARKDAV_PASSWORD"} {
		t.Setenv(key, "do-not-inherit")
	}
	const mediaURL = "http://127.0.0.1:8888/movie%20night/1%20%232.mkv"
	var imported string
	for _, key := range []string{"p", "a", "a"} {
		capture := filepath.Join(t.TempDir(), "arg")
		t.Setenv("QUARKDAV_TEST_PLAYER_CAPTURE", capture)
		drive(m, press(m, key))
		if m.failed {
			t.Fatal(m.notice)
		}
		arg := capturedPlayerArg(t, capture)
		if key == "p" && arg != mediaURL {
			t.Fatalf("invalid media URL %q", arg)
		}
		if key == "a" {
			content, err := os.ReadFile(arg)
			if err != nil || filepath.Ext(arg) != ".m3u8" || !strings.Contains(string(content), mediaURL) {
				t.Fatalf("invalid playlist %q", arg)
			}
			if imported != "" && arg != imported {
				t.Fatal("repeated import created another copy")
			}
			imported = arg
		}
	}
	drive(m, press(m, "m"))
	exported, err := filepath.Glob(filepath.Join(filepath.Dir(m.session), "playlists", "*.m3u8"))
	if err != nil || len(exported) != 1 || exported[0] == imported {
		t.Fatalf("expected only the explicit export in playlists: %v, %v", exported, err)
	}
	queued := press(m, "a")
	m.server.Close()
	drive(m, queued)
	if !m.failed {
		t.Fatal("launched a playlist after service shutdown")
	}
	if _, err := os.Stat(imported); !os.IsNotExist(err) {
		t.Fatalf("temporary playlist survived shutdown: %v", err)
	}
	if _, err := os.Stat(exported[0]); err != nil {
		t.Fatalf("explicit export lost: %v", err)
	}
}

func TestPlaylistLaunchFailure(t *testing.T) {
	m, _ := uiFixture(t)
	dir := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, dir)
	}
	m.server = &server{Server: &http.Server{Addr: "127.0.0.1:8888"}}
	m.player = vlc
	m.playerPaths[vlc] = filepath.Join(dir, "missing")
	m.browser.items = []quark.FileItem{{FileName: "movie.mkv"}}
	drive(m, m.exportPlaylist(true))
	if !m.failed {
		t.Fatal("missing player not reported")
	}
	for _, path := range []string{dir, filepath.Join(filepath.Dir(m.session), "playlists")} {
		if files, err := filepath.Glob(filepath.Join(path, "*.m3u8")); err != nil || len(files) != 0 {
			t.Fatalf("failed import left files: %v, %v", files, err)
		}
	}
}

func TestPlaylistCleanupPreservesReplacement(t *testing.T) {
	s := &server{Server: &http.Server{Addr: "127.0.0.1:8888"}}
	p, err := writePlaylist(s, t.TempDir(), "/", []quark.FileItem{{FileName: "movie.mkv"}})
	if err != nil {
		t.Fatal(err)
	}
	s.playlists = map[string]playlist{"movie": p}
	if err := os.Rename(p.name, p.name+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.name, []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if data, err := os.ReadFile(p.name); err != nil || string(data) != "other" {
		t.Fatalf("unrelated file lost: %v, %q", err, data)
	}
}

func TestNativePlayerListAndNavigation(t *testing.T) {
	for osName, want := range map[string][]int{
		"windows": {potPlayer, vlc, mpv},
		"darwin":  {infuse, vlc, mpv},
		"linux":   {vlc, mpv},
	} {
		if got := playersFor(osName); !slices.Equal(got, want) {
			t.Fatalf("%s: %v, want %v", osName, got, want)
		}
	}
	m, _ := uiFixture(t)
	if runtime.GOOS != "darwin" && strings.Contains(m.View(), "Infuse") {
		t.Fatal("unexpected macOS guidance on home screen")
	}
	press(m, "4")
	for _, want := range localPlayers {
		if m.player != want {
			t.Fatalf("selected %d, want %d", m.player, want)
		}
		if strings.Contains(m.View(), "Infuse") != (runtime.GOOS == "darwin") {
			t.Fatal(m.View())
		}
		press(m, "right")
	}
	press(m, "left")
	if m.player != mpv {
		t.Fatal("reverse wrapping failed")
	}
	if runtime.GOOS != "darwin" {
		if msg := launchPlayer(infuse, "", "http://127.0.0.1/")().(notice); !msg.failed {
			t.Fatal("attempted to start Infuse outside macOS")
		}
	}
}

func TestPlayerDetectionAndManualOverride(t *testing.T) {
	m, _ := uiFixture(t)
	press(m, "4")
	scan := press(m, "r")
	if scan == nil || !m.scanning || press(m, "r") != nil {
		t.Fatal("expected one pending scan")
	}
	makeFile := func(dir string) string {
		file := filepath.Join(dir, playerExecutables(mpv)[0])
		if err := os.WriteFile(file, []byte("fake player"), 0700); err != nil {
			t.Fatal(err)
		}
		return file
	}
	automatic := makeFile(t.TempDir())
	custom := makeFile(t.TempDir())
	m.Update(detectedPlayers{mpv: automatic})
	if m.scanning || m.player != mpv || !strings.Contains(m.View(), "已检测") || m.playerFile(mpv) != automatic {
		t.Fatal(m.View())
	}
	press(m, "e")
	press(m, `"`+filepath.Dir(custom)+`"`)
	press(m, "enter")
	if m.failed || m.playerFile(mpv) != custom || !strings.Contains(m.View(), "已指定") {
		t.Fatal(m.View())
	}
	press(m, "r")
	m.Update(detectedPlayers{vlc: automatic, mpv: automatic})
	if m.player != mpv || m.playerFile(mpv) != custom {
		t.Fatal("scan replaced user's choice")
	}
	m.submit(playerPath, filepath.Join(t.TempDir(), "missing"))
	if !m.failed || m.playerFile(mpv) != custom {
		t.Fatal("invalid override replaced valid path")
	}
	m.submit(playerPath, "")
	if m.playerFile(mpv) != automatic {
		t.Fatal("clearing path did not restore detection")
	}
	m.applyDetection(detectedPlayers{})
	if m.playerFile(mpv) != "" || !strings.Contains(m.View(), "未找到") {
		t.Fatal("stale result")
	}
}
