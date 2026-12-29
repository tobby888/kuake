package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

func (m *model) selectedName() string {
	if p := m.picker; p != nil {
		if m.confirmingUpload() {
			return p.item.FileName
		}
		if !p.loading && p.cursor >= 0 && p.cursor < len(p.entries) {
			return p.entries[p.cursor].Name()
		}
		return ""
	}
	if m.page == caches {
		v, _ := m.cache.selected()
		return v.name
	}
	if (m.page == files || m.page == service && m.playAfterStart != "") && m.browser.loading == nil {
		if item, ok := m.browser.selected(); ok {
			return item.FileName
		}
	}
	return ""
}

// Wrap the original name before shortening anything. Keep spaces at a
// line break and preserve the extension if a preview runs out of rows.
func nameLines(name string, width, limit int) []string {
	parts := strings.Split(ansi.Hardwrap(clean(name), width, true), "\n")
	if limit > 0 && len(parts) > limit {
		parts[limit-1] = fileLabel(strings.Join(parts[limit-1:], ""), width)
		return parts[:limit]
	}
	// Keep a short extension with the end of the title instead of leaving
	// a few characters alone on the last line.
	last := len(parts) - 1
	if last > 0 && ansi.StringWidth(parts[last]) < min(16, width/2) {
		prev := parts[last-1]
		prefix := ansi.Truncate(prev, width/2, "")
		parts[last-1] = prefix
		parts[last] = prev[len(prefix):] + parts[last]
	}
	return parts
}

func nameHeading(w int, shortcut bool) line {
	label := "    名称"
	if shortcut {
		label += "   f 全名"
	}
	return hot("f", soft.Render(fit(label, w)))
}

func (m *model) namePreview(w int) []line {
	prefix := text(badge.Render(" f 全名 ") + "  ")
	parts := nameLines(m.selectedName(), w-prefix.width(), 2)
	rows := make([]line, 2)
	for i, part := range parts {
		rows[i] = hot("f", prefix.text+bold.Render(part))
		prefix = text(spaces(prefix.width()))
	}
	return rows
}

// Keep a snapshot while the dialog is open, even if a transfer refreshes
// the listing in the background.
type nameDialog struct {
	name string
	page int
}

func (d *nameDialog) pages(w, h int) ([]string, int, int) {
	lines := nameLines(d.name, max(2, w-4), 0)
	rows := max(1, h-6)
	return lines, rows, (len(lines) + rows - 1) / rows
}

func (m *model) nameKey(key string) {
	d := m.fullName
	_, _, count := d.pages(m.span(), m.height)
	switch key {
	case "esc", "f", "enter", "q":
		m.fullName = nil
	case "up", "left", "pgup", "k":
		d.page = max(0, d.page-1)
	case "down", "right", "pgdown", "j", " ":
		d.page = min(count-1, d.page+1)
	case "home":
		d.page = 0
	case "end":
		d.page = count - 1
	}
}

func (d *nameDialog) view(w, h int) []line {
	lines, rows, count := d.pages(w, h)
	title := "完整名称"
	actions := []button{{"esc", "返回"}}
	if count > 1 {
		title += fmt.Sprintf("  %d / %d", d.page+1, count)
		actions = []button{{"pgup", "上一页"}, {"pgdown", "下一页"}, {"esc", "返回"}}
	}
	start := d.page * rows
	body := []line{{}}
	for _, part := range lines[start:min(start+rows, len(lines))] {
		body = append(body, text(bold.Render(part)))
	}
	if count > 1 {
		// The page buttons stay under the mouse on the shorter last page.
		for len(body) < rows+1 {
			body = append(body, line{})
		}
	}
	body = append(body, line{}, rule(w-4), buttons(w-4, actions...))
	return place(panel(title, body, w, h), w, h)
}
