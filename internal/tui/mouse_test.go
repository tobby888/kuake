package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/kuake/quarkdav/internal/testquark"
)

func mouseFixture(t *testing.T) (*model, *testquark.Server) {
	t.Helper()
	t.Setenv("QUARKDAV_QR_MODE", "public")
	m, s := uiFixture(t)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	return m, s
}

// Locate terminal cells from the rendered text, independently of the hit map.
func mouseAt(t *testing.T, m *model, label string) tea.MouseMsg {
	t.Helper()
	view := ansi.Strip(m.View())
	for y, line := range strings.Split(view, "\n") {
		if label == "播放器" || label == "服务" || label == "账号" || label == "文件" {
			if !strings.Contains(line, "账号") || !strings.Contains(line, "播放器") {
				continue
			}
		}
		if left, _, ok := strings.Cut(line, label); ok {
			x := lipgloss.Width(left) + lipgloss.Width(label)/2
			return tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress}
		}
	}
	t.Fatalf("missing %q in\n%s", label, view)
	return tea.MouseMsg{}
}

func clickLabel(t *testing.T, m *model, label string) tea.Cmd {
	t.Helper()
	_, cmd := m.Update(mouseAt(t, m, label))
	return cmd
}

func TestMouseTabsAndModalInput(t *testing.T) {
	m, _ := mouseFixture(t)
	tab := mouseAt(t, m, "播放器")
	clickLabel(t, m, "导入 Cookie")
	press(m, "test-secret")
	m.Update(tab)
	if m.page != account || m.field != cookie || strings.Contains(m.View(), "test-secret") {
		t.Fatal("cookie editor leaked its value or allowed tab navigation")
	}
	clickLabel(t, m, "取消")
	if m.field != noField || m.input.Value() != "" {
		t.Fatal("cancel did not clear the editor")
	}
	clickLabel(t, m, "播放器")
	clickLabel(t, m, playerNames[mpv])
	m.Update(detectedPlayers{vlc: "detected"})
	if m.page != players || m.player != mpv {
		t.Fatal("detection overrode a player chosen by mouse")
	}
}

func TestMouseFileSelectionAndDoubleClick(t *testing.T) {
	m, s := mouseFixture(t)
	for i := 0; i < 50; i++ {
		s.CreateFolder("0", fmt.Sprintf("目录%02d", i))
	}
	drive(m, clickLabel(t, m, "扫码登录"))
	// A click near the bottom must not recenter the list under the pointer.
	view := ansi.Strip(m.View())
	last := 0
	for last < 49 && strings.Contains(view, fmt.Sprintf("目录%02d", last+1)) {
		last++
	}
	if last == 0 || last == 49 {
		t.Fatalf("expected a scrollable list, got\n%s", view)
	}
	name := fmt.Sprintf("目录%02d", last)
	at := mouseAt(t, m, name)
	m.Update(at)
	release := at
	release.Action = tea.MouseActionRelease
	m.Update(release)
	lines := strings.Split(ansi.Strip(m.View()), "\n")
	if m.browser.cursor != last || m.browser.loading != nil || at.Y >= len(lines) || !strings.Contains(lines[at.Y], name) {
		t.Fatalf("single click moved or opened %q\n%s", name, m.View())
	}
	_, cmd := m.Update(at)
	drive(m, cmd)
	if m.browser.dir() != "/"+name {
		t.Fatalf("double click opened %q, want %q", m.browser.dir(), name)
	}
	drive(m, clickLabel(t, m, "上级"))
	wheel := mouseAt(t, m, fmt.Sprintf("目录%02d", last-1))
	wheel.Button = tea.MouseButtonWheelDown
	m.Update(wheel)
	if m.browser.dir() != "/" || m.browser.cursor <= last {
		t.Fatalf("wheel did not advance the selection\n%s", m.View())
	}
}

func TestMouseFilterAndDownload(t *testing.T) {
	m, s := mouseFixture(t)
	s.CreateFile("0", "01.txt", nil)
	s.CreateFile("0", "02.txt", nil)
	drive(m, clickLabel(t, m, "扫码登录"))
	clickLabel(t, m, "筛选")
	press(m, "02")
	clickLabel(t, m, "确认")
	drive(m, clickLabel(t, m, "刷新"))
	if len(m.browser.items) != 1 || m.browser.items[0].FileName != "02.txt" {
		t.Fatal("refresh lost the filter")
	}
	m.localDir = t.TempDir()
	download := mouseAt(t, m, "下载")
	_, cmd := m.Update(download)
	drive(m, cmd)
	m.Update(download) // A rapid second press must not also select Save.
	if m.picker == nil || m.picker.upload || m.picker.item.FileName != "02.txt" || m.job != nil {
		t.Fatal("download must first ask for a destination for the filtered selection")
	}
	drive(m, clickLabel(t, m, "保存到此处"))
	if _, err := os.Stat(filepath.Join(m.localDir, "02.txt")); err != nil {
		t.Fatalf("download failed: %v\n%s", err, m.View())
	}
}

func TestMouseUploadRequiresConfirmation(t *testing.T) {
	m, s := mouseFixture(t)
	drive(m, clickLabel(t, m, "扫码登录"))
	m.localDir = t.TempDir()
	const name = "本地文件.txt"
	if err := os.WriteFile(filepath.Join(m.localDir, name), []byte("mock"), 0600); err != nil {
		t.Fatal(err)
	}
	drive(m, clickLabel(t, m, "上传"))
	at := mouseAt(t, m, name)
	m.Update(at)
	_, cmd := m.Update(at)
	drive(m, cmd)
	at.Action = tea.MouseActionRelease
	m.Update(at)
	if m.picker == nil || m.picker.item.FileName != name || m.job != nil || s.PreCount() != 0 {
		t.Fatal("choosing a local file must stop at the upload confirmation")
	}
	drive(m, clickLabel(t, m, "重新选择"))
	if m.picker == nil || m.picker.item.FileName != "" || s.PreCount() != 0 {
		t.Fatal("backing out of an upload must return to the picker")
	}
}

func TestMouseServiceAndQuit(t *testing.T) {
	m, _ := mouseFixture(t)
	drive(m, clickLabel(t, m, "扫码登录"))
	clickLabel(t, m, "服务")
	clickLabel(t, m, "服务端口")
	if m.field != port {
		t.Fatal("port editor did not open")
	}
	m.input.SetValue("0")
	clickLabel(t, m, "确认")
	if m.field != noField || m.settings.port != "0" {
		t.Fatal("port editor did not save")
	}
	cmd := clickLabel(t, m, "启动服务")
	if cmd == nil || m.server == nil {
		t.Fatal(m.View())
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	if clickLabel(t, m, "退出") != nil || !m.confirmQuit {
		t.Fatal("quit bypassed confirmation with a running server")
	}
	if quit := clickLabel(t, m, "确认退出"); quit == nil {
		t.Fatal("confirm did not request exit")
	} else if _, ok := quit().(tea.QuitMsg); !ok {
		t.Fatal("confirmation did not issue a quit command")
	}
	clickLabel(t, m, "返回")
	clickLabel(t, m, "服务")
	clickLabel(t, m, "停止服务")
	if m.server != nil {
		t.Fatal("server still running")
	}
	select {
	case msg := <-done:
		m.Update(msg)
	case <-m.ctx.Done():
		t.Fatal("server did not stop")
	}
}

func TestMouseNarrowListAndBreadcrumb(t *testing.T) {
	m, s := mouseFixture(t)
	parent := s.CreateFolder("0", "我的项目")
	for i := 0; i < 25; i++ {
		s.CreateFolder(parent, fmt.Sprintf("资料%02d", i))
	}
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 15})
	drive(m, clickLabel(t, m, "扫码登录"))
	row := mouseAt(t, m, "我的项目")
	for _, button := range []tea.MouseButton{tea.MouseButtonRight, tea.MouseButtonMiddle} {
		row.Button = button
		m.Update(row)
	}
	if m.browser.loading != nil {
		t.Fatal("non-left button opened the folder")
	}
	clickLabel(t, m, "我的项目")
	drive(m, clickLabel(t, m, "打开"))
	last := mouseAt(t, m, "资料05")
	last.X = lipgloss.Width(strings.Split(ansi.Strip(m.View()), "\n")[last.Y]) - 1
	m.Update(last)
	if m.browser.cursor != 24 || !strings.Contains(m.View(), "资料24") {
		t.Fatal("clicking the end of the scrollbar did not reach the last row")
	}
	m.Update(tea.WindowSizeMsg{Width: 160, Height: 36})
	drive(m, clickLabel(t, m, "我的网盘"))
	if m.browser.dir() != "/" || len(m.browser.items) != 1 {
		t.Fatal(m.View())
	}
}

func TestMouseEditorOffsetAndStalePaste(t *testing.T) {
	m, _ := mouseFixture(t)
	clickLabel(t, m, "导入 Cookie")
	oldID := m.editID
	clickLabel(t, m, "取消")
	clickLabel(t, m, "播放器")
	clickLabel(t, m, "指定路径")
	m.Update(pasted{oldID, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("secret")}})
	if m.input.Value() != "" {
		t.Fatal("clipboard leaked from a previous editor")
	}
	prefix := strings.Repeat("测试", 40)
	press(m, prefix+"中间位置/abc.exe")
	for _, w := range []int{40, 80, 145} {
		m.Update(tea.WindowSizeMsg{Width: w, Height: 20})
		at := mouseAt(t, m, "间")
		m.Update(at)
		if m.input.Position() != len([]rune(prefix))+1 || mouseAt(t, m, "间").X != at.X {
			t.Fatalf("cursor or text shifted at width %d\n%s", w, m.View())
		}
	}
}

func TestMouseCancelQR(t *testing.T) {
	m, _ := mouseFixture(t)
	qr := clickLabel(t, m, "扫码登录")().(authMsg)
	m.Update(qr)
	for _, h := range []int{15, 60} {
		m.Update(tea.WindowSizeMsg{Width: 80, Height: h})
		if strings.Contains(m.View(), qr.qr) {
			t.Fatal("exposed login URL")
		}
		mouseAt(t, m, "打开二维码图片")
	}
	clickLabel(t, m, "取消")
	if m.auth != nil {
		t.Fatal("cancel left login active")
	}
}
