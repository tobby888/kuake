package tui

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlayCachedVideoOffline(t *testing.T) {
	m, _ := uiFixture(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m.player = vlc
	m.playerPaths[vlc] = exe
	dir := t.TempDir()
	path := filepath.Join(dir, "影片 #1 & 50% (中文).mkv")
	if err := os.WriteFile(path, []byte("movie"), 0600); err != nil {
		t.Fatal(err)
	}
	capture := filepath.Join(dir, "arg")
	t.Setenv("QUARKDAV_TEST_PLAYER_CAPTURE", capture)
	t.Setenv("QUARK_COOKIE", "do-not-inherit")
	t.Setenv("QUARKDAV_USER", "do-not-inherit")
	t.Setenv("QUARKDAV_PASSWORD", "do-not-inherit")
	ctx, cancel := context.WithCancel(m.ctx)
	defer cancel()
	pending := &videoBuffer{cancel: cancel}
	m.buffer = pending
	drive(m, m.playCachedVideo(path))
	if m.failed || !strings.Contains(m.notice, "本地缓存") || m.client != nil || m.server != nil {
		t.Fatalf("offline playback failed: %s", m.notice)
	}
	if got := capturedPlayerArg(t, capture); got != path {
		t.Fatalf("player received %q, want %q", got, path)
	}
	if ctx.Err() == nil || m.buffer != nil || m.finishBuffer(bufferReady{buffer: pending}) != nil {
		t.Fatal("pending online playback survived local playback")
	}
}

func TestPlayCachedVideoPlayerUnavailable(t *testing.T) {
	m, _ := uiFixture(t)
	path := filepath.Join(t.TempDir(), "video.mp4")
	m.scanning = true
	if m.playCachedVideo(path) != nil || m.failed || !strings.Contains(m.notice, "正在检测") {
		t.Fatalf("expected player scan notice, got %q", m.notice)
	}
	m.applyDetection(detectedPlayers{})
	drive(m, m.playCachedVideo(path))
	if !m.failed || !strings.Contains(m.notice, "按 4") {
		t.Fatalf("missing player not reported: %s", m.notice)
	}
}

func TestInfusePlaybackArgument(t *testing.T) {
	path := filepath.Join(t.TempDir(), "视频 #1 & 2.mp4")
	if got := infuseArgument(path); got != path {
		t.Fatalf("local document was escaped: %s", got)
	}
	const stream = "http://127.0.0.1:8888/movie%20night/1%20%232.mkv"
	u, err := url.Parse(infuseArgument(stream))
	if err != nil || u.Scheme != "infuse" || u.Host != "x-callback-url" || u.Path != "/play" || u.Query().Get("url") != stream {
		t.Fatalf("invalid Infuse stream URL: %v, %v", u, err)
	}
}
