package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

func tone(light, dark string) lipgloss.AdaptiveColor {
	return lipgloss.AdaptiveColor{Light: light, Dark: dark}
}

var (
	aqua   = lipgloss.NewStyle().Foreground(tone("#007366", "#5DE2C5")).Bold(true)
	blue   = lipgloss.NewStyle().Foreground(tone("#3059B0", "#93BBFF"))
	muted  = lipgloss.NewStyle().Foreground(tone("#536480", "#9AAAC1"))
	edge   = lipgloss.NewStyle().Foreground(tone("#AEBCD2", "#3E4F65"))
	warn   = lipgloss.NewStyle().Foreground(tone("#AE331B", "#FFA389")).Bold(true)
	bold   = lipgloss.NewStyle().Bold(true)
	badge  = bold.Foreground(lipgloss.Color("#082E31")).Background(lipgloss.Color("#60E1C3"))
	focus  = bold.Foreground(tone("#103F5B", "#D4F9FF")).Background(tone("#CFE9F7", "#184558"))
	soft   = lipgloss.NewStyle().Foreground(tone("#24416A", "#D1E0FA")).Background(tone("#EAF0FA", "#223044"))
	danger = bold.Foreground(tone("#9F321F", "#FFB69F")).Background(tone("#FCE6E2", "#472C32"))
)

func cut(s string, w int) string {
	if w < 1 {
		return ""
	}
	return ansi.Truncate(s, w, "…")
}

func fit(s string, w int) string {
	s = cut(s, w)
	return s + spaces(w-lipgloss.Width(s))
}

func spaces(n int) string { return strings.Repeat(" ", max(0, n)) }

func tail(s string, w int) string {
	if w < 1 {
		return ""
	}
	if n := lipgloss.Width(s); n > w {
		return ansi.TruncateLeft(s, n-w+1, "…")
	}
	return s
}

// A line carries its interactive spans in terminal cells. Layout operations
// move the text and the spans together, including when centering a dialog.
type hit struct {
	start, end int
	key        string
	index      int
}

type line struct {
	text string
	hits []hit
}

func text(s string) line  { return line{text: s} }
func (l line) width() int { return lipgloss.Width(l.text) }

func indexed(key string, index int, s string) line {
	return line{s, []hit{{0, lipgloss.Width(s), key, index}}}
}

func hot(key, s string) line { return indexed(key, 0, s) }

func join(parts ...line) line {
	var out line
	var b strings.Builder
	x := 0
	for _, part := range parts {
		for _, h := range part.hits {
			h.start += x
			h.end += x
			out.hits = append(out.hits, h)
		}
		b.WriteString(part.text)
		x += part.width()
	}
	out.text = b.String()
	return out
}

func (l line) clipped(w int) line {
	if l.width() <= w {
		return l
	}
	out := text(cut(l.text, w))
	for _, h := range l.hits {
		h.end = min(h.end, out.width()-1)
		if h.start < h.end {
			out.hits = append(out.hits, h)
		}
	}
	return out
}

func sides(left, right line, w int) line {
	left = left.clipped(w - right.width())
	return join(left, text(spaces(w-left.width()-right.width())), right)
}

func center(l line, w int) line {
	return join(text(spaces((w-l.width())/2)), l)
}

func rule(w int) line { return text(edge.Render(strings.Repeat("─", w))) }

func keyName(key string) string {
	switch key {
	case "enter":
		return "Enter"
	case "esc":
		return "Esc"
	case "ctrl+v":
		return "Ctrl+V"
	case "tab":
		return "Tab"
	case "left":
		return "←"
	case " ":
		return "空格"
	}
	return key
}

type button struct{ key, label string }

// Group navigation and selection commands separately from actions on files.
func toolbar(w int, left, right []button) line {
	l, r := buttons(w, left...), buttons(w, right...)
	if l.width()+r.width()+3 <= w {
		return sides(l, r, w)
	}
	return buttons(w, append(left, right...)...)
}

// Show the keyboard equivalent on each button whenever the group fits.
func buttons(w int, items ...button) line {
	total := len(items) - 1
	compact := total
	for _, b := range items {
		total += 4 + lipgloss.Width(keyName(b.key)+b.label)
		compact += 2 + lipgloss.Width(b.label)
	}
	var parts []line
	for i, b := range items {
		if i > 0 {
			parts = append(parts, text(" "))
		}
		style := soft
		switch b.key {
		case "enter", " ":
			style = badge
		case "s", "x", "y":
			style = danger
		}
		label := b.label
		if total <= w {
			label = keyName(b.key) + "  " + label
		}
		if compact <= w {
			label = " " + label + " "
		}
		parts = append(parts, hot(b.key, style.Render(label)))
	}
	return join(parts...)
}

// A framed group of controls. At short heights, remove blank lines first.
func panel(title string, body []line, w, h int) []line {
	if len(body)+2 > h {
		var compact []line
		for _, l := range body {
			if l.text != "" {
				compact = append(compact, l)
			}
		}
		body = compact
	}
	top := edge.Render("╭─ ") + aqua.Render(title) + edge.Render(" "+strings.Repeat("─", w-5-lipgloss.Width(title))+"╮")
	lines := []line{text(top)}
	side := text(edge.Render("│"))
	for _, l := range body[:min(len(body), max(0, h-2))] {
		lines = append(lines, join(side, text(" "), sides(l, text(" "), w-3), side))
	}
	return append(lines, text(edge.Render("╰"+strings.Repeat("─", w-2)+"╯")))
}

func place(lines []line, w, h int) []line {
	out := make([]line, h)
	start := max(0, (h-len(lines))/2)
	for i, l := range lines[:min(h, len(lines))] {
		out[start+i] = center(l, w)
	}
	return out
}
