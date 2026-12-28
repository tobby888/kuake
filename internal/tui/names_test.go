package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/kuake/quarkdav/pkg/quark"
)

func TestNameLinesPreserveText(t *testing.T) {
	name := "目录  第 02 集  🎬  夏日 e\u0301  [中文版]  " + strings.Repeat("远洋的鲸鱼", 22) + ".mkv"
	for _, width := range []int{28, 29, 34, 66, 72, 113} {
		parts := nameLines(name, width, 0)
		if strings.Join(parts, "") != name {
			t.Fatalf("lost text at %d cells: %q", width, parts)
		}
		for _, part := range parts {
			if lipgloss.Width(part) > width {
				t.Fatalf("overflow at %d cells: %q", width, part)
			}
		}
		short := nameLines(name, width, 2)
		if len(short) != 2 || !strings.HasSuffix(short[1], ".mkv") || lipgloss.Width(short[1]) > width {
			t.Fatalf("bad preview at %d cells: %q", width, short)
		}
	}
}

func TestLongNameSelectionAndDetails(t *testing.T) {
	m := playbackView()
	defer m.client.Close()
	const folder = "春季资料合集 第三版 · 01-09 视频源文件、未剪辑片段与最终确认版 素材备份（附中英字幕）"
	const file = "Ocean Stories S01E02 远洋的巨鲸与鲨鱼 [4K HDR][国语中英双字幕][杜比全景声].mkv"
	m.browser.items[0] = quark.FileItem{FID: "folder", FileName: folder, Dir: true}
	m.browser.items[1].FileName = file
	for _, wh := range [][2]int{{80, 24}, {120, 30}, {180, 32}} {
		m.Update(tea.WindowSizeMsg{Width: wh[0], Height: wh[1]})
		for i, name := range []string{folder, file} {
			press(m, "home")
			if i == 1 {
				press(m, "down")
			}
			_, _ = m.Update(tick(time.Now()))
			view := ansi.Strip(m.View())
			if lipgloss.Width(view) > m.width || lipgloss.Height(view) != m.height {
				t.Fatal(view)
			}
			width := 29 // wide screens use the details pane
			if wh[0] == 80 {
				width = m.span() - 10
			}
			for _, part := range nameLines(name, width, 0) {
				if !strings.Contains(view, part) {
					t.Fatalf("missing %q after selection at %dx%d\n%s", part, m.width, m.height, view)
				}
			}
			clickLabel(t, m, "全名")
			if m.fullName == nil || m.fullName.name != name || !strings.Contains(m.View(), "完整名称") {
				t.Fatal(m.View())
			}
			press(m, "esc")
			if m.browser.cursor != i || m.fullName != nil {
				t.Fatal("selection changed after viewing a name")
			}
		}
	}
}

func TestFullNamePagesAndResize(t *testing.T) {
	m := playbackView()
	defer m.client.Close()
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 15})
	m.browser.items[0].FileName = "开头" + strings.Repeat("很长的名称", 43) + "最后一集.mkv"
	m.browser.videosOnly = true
	press(m, "f")
	if !strings.Contains(m.View(), "开头") || !strings.Contains(m.View(), "1 / 2") {
		t.Fatal(m.View())
	}
	next := mouseAt(t, m, "下一页")
	m.Update(next)
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "最后一集.mkv") || !strings.Contains(view, "2 / 2") ||
		lipgloss.Width(view) > 40 || lipgloss.Height(view) != 15 || mouseAt(t, m, "上一页").Y != next.Y {
		t.Fatal(view)
	}
	next.Button = tea.MouseButtonWheelUp
	m.Update(next)
	if !strings.Contains(m.View(), "开头") || m.browser.cursor != 0 {
		t.Fatal(m.View())
	}
	press(m, "pgdown")
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	if !strings.Contains(m.View(), "开头") || !strings.Contains(m.View(), "最后一集.mkv") {
		t.Fatal(m.View())
	}
	if cmd := press(m, "enter"); cmd != nil || m.fullName != nil || !m.browser.videosOnly || m.buffer != nil {
		t.Fatal("name dialog changed the filter or started playback")
	}
}

func TestLocalNameAndUploadConfirmation(t *testing.T) {
	m, _ := mouseFixture(t)
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 15})
	dir := t.TempDir()
	const name = "2026年春季旅行资料整理 第三版 仅用于确认的最终稿 中文字幕.txt"
	if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
		t.Fatal(err)
	}
	m.localDir = dir
	drive(m, m.chooseLocal(true, quark.FileItem{}))
	clickLabel(t, m, "全名")
	if m.fullName == nil || m.fullName.name != name {
		t.Fatal(m.View())
	}
	clickLabel(t, m, "返回")
	drive(m, press(m, "enter"))
	if !m.confirmingUpload() || !strings.Contains(m.View(), "中文字幕.txt") {
		t.Fatal(m.View())
	}
	press(m, "f")
	if cmd := press(m, "enter"); cmd != nil || !m.confirmingUpload() || m.job != nil {
		t.Fatal("closing name dialog started upload")
	}
	drive(m, m.chooseLocal(false, quark.FileItem{FileName: name}))
	clickLabel(t, m, "保存 ")
	if m.fullName == nil || m.fullName.name != name {
		t.Fatal(m.View())
	}
}
