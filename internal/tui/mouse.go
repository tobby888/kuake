package tui

import (
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type rowClick struct {
	index, y int
	at       time.Time
}

// Keep the list still on selection, moving it only when the cursor would
// otherwise be outside the visible rows. This keeps double clicks stable.
func (m *model) ensureVisible() {
	if m.field != noField {
		m.ensureCursorVisible()
	}
	n := m.rows()
	if p := m.picker; p != nil {
		p.top = listTop(p.top, p.cursor, len(p.entries), n)
	}
	b := &m.browser
	b.top = listTop(b.top, b.cursor, len(b.items), n)
	c := &m.cache
	c.top = listTop(c.top, c.cursor, len(c.items), n)
}

func listTop(top, cursor, total, rows int) int {
	return max(0, min(max(top, cursor-rows+1), cursor, total-rows))
}

func (m *model) scroll(delta int) {
	b := &m.browser
	pos, top, count := &b.cursor, &b.top, len(b.items)
	if p := m.picker; p != nil {
		pos, top, count = &p.cursor, &p.top, len(p.entries)
	} else if m.page == caches {
		pos, top, count = &m.cache.cursor, &m.cache.top, len(m.cache.items)
	}
	if count > m.rows() {
		delta *= 3
	}
	*pos = max(0, min(count-1, *pos+delta))
	*top += delta
}

func (m *model) mouse(v tea.MouseMsg) tea.Cmd {
	if v.Action != tea.MouseActionPress {
		return nil
	}
	prev := m.lastClick
	m.lastClick = rowClick{}
	if m.fullName != nil {
		switch v.Button {
		case tea.MouseButtonWheelUp:
			return m.activate("pgup")
		case tea.MouseButtonWheelDown:
			return m.activate("pgdown")
		}
	}
	if v.Button != tea.MouseButtonLeft && v.Button != tea.MouseButtonWheelUp && v.Button != tea.MouseButtonWheelDown {
		return nil
	}
	rows, _ := m.layout()
	if v.Y < 0 || v.Y >= len(rows) {
		return nil
	}
	for _, h := range rows[v.Y].hits {
		if v.X < h.start || v.X >= h.end {
			continue
		}
		if v.Button != tea.MouseButtonLeft {
			if h.key == "shareRow" {
				if v.Button == tea.MouseButtonWheelUp {
					m.linkMoveCursor(-1)
				} else {
					m.linkMoveCursor(1)
				}
				return nil
			}
			if h.key == "row" || h.key == "track" {
				if v.Button == tea.MouseButtonWheelUp {
					m.scroll(-1)
				} else {
					m.scroll(1)
				}
			}
			return nil
		}
		switch h.key {
		case "shareRow":
			// Preview clicks only toggle the selection. The transfer requires
			// the confirmation button or Enter, even on a double click.
			m.links.cursor = h.index
			return m.linkKey(" ")
		case "row", "track":
			if m.picker != nil {
				m.picker.cursor = h.index
			} else if m.page == caches {
				m.cache.cursor = h.index
			} else {
				m.browser.cursor = h.index
			}
			if h.key == "track" {
				return nil
			}
			if prev.y == v.Y && prev.index == h.index && time.Since(prev.at) < 450*time.Millisecond {
				return m.activate("enter")
			}
			m.lastClick = rowClick{h.index, v.Y, time.Now()}
		case "crumb":
			return m.list(m.browser.trail[:h.index], false, "")
		case "player":
			m.player, m.playerChosen = h.index, true
			m.say("", false)
		case "input":
			value := m.inputValue()
			pos, x := h.index, h.start
			for pos < len(value) {
				x += lipgloss.Width(string(value[pos]))
				if x > v.X {
					break
				}
				pos++
			}
			m.input.SetCursor(pos)
		default:
			return m.activate(h.key)
		}
		return nil
	}
	return nil
}
