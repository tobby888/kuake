package tui

import (
	"context"
	"fmt"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/kuake/quarkdav/pkg/quark"
)

// Keep the exact selection shown for confirmation even if a background
// transfer refreshes the directory. Never submit the same dialog twice.
type shareDialog struct {
	item    quark.FileItem
	cancel  context.CancelFunc
	created *quark.CreatedShare
}

type createdShareMsg struct {
	dialog *shareDialog
	link   *quark.CreatedShare
	err    error
}

func (m *model) shareKey(key string) tea.Cmd {
	d := m.outgoing
	if key == "esc" || key == "q" {
		m.outgoing = nil
		m.say("", false)
		if d.cancel != nil {
			d.cancel()
			m.say("已停止等待，请在夸克网盘查看分享记录", true)
		}
		return nil
	}
	if d.cancel != nil {
		return nil
	}
	if d.created != nil {
		if key == "c" {
			value := d.created.ShareURL + " 提取码 " + d.created.Passcode
			copyText := m.copyText
			return func() tea.Msg {
				if copyText(value) != nil {
					return notice{"无法访问剪贴板，请手动复制", true}
				}
				return notice{"已复制链接和提取码", false}
			}
		}
		return nil
	}
	switch key {
	case "f":
		m.fullName = &nameDialog{name: d.item.FileName}
	case "enter":
		ctx, cancel := context.WithCancel(m.ctx)
		d.cancel = cancel
		c := m.client
		return func() tea.Msg {
			link, err := c.CreatePrivateShare(ctx, d.item.FID, d.item.FileName)
			return createdShareMsg{d, link, err}
		}
	}
	return nil
}

func (m *model) handleCreatedShare(msg createdShareMsg) {
	d := m.outgoing
	if d == nil || msg.dialog != d || d.cancel == nil {
		return
	}
	d.cancel()
	d.cancel = nil
	if msg.err != nil {
		m.outgoing = nil
		m.say("请先核对分享记录 · "+reason(msg.err), true)
		return
	}
	m.say("", false)
	d.created = msg.link
}

func (m *model) shareView(w, h int) []line {
	d := m.outgoing
	pw := min(w, 70)
	cw := pw - 4
	title := "确认创建私密分享"
	scope := "文件"
	if d.item.IsDir() {
		scope = "整个文件夹"
	}
	body := []line{{}, text(aqua.Render(fmt.Sprintf("%s · %d 天有效 · 需提取码", scope, quark.PrivateShareDays)))}
	for _, part := range nameLines(d.item.FileName, cw, 2) {
		l := text(bold.Render(part))
		if d.cancel == nil && d.created == nil {
			l = hot("f", l.text)
		}
		body = append(body, l)
	}
	body = append(body, line{})
	switch {
	case d.cancel != nil:
		title = "正在创建私密分享…"
		body = append(body, buttons(cw, button{"esc", "停止等待"}))
	case d.created != nil:
		title = "已创建私密分享"
		for _, part := range nameLines(d.created.ShareURL, cw, h-10) {
			body = append(body, text(blue.Render(part)))
		}
		body = append(body, text("提取码  "+bold.Render(d.created.Passcode)), line{},
			buttons(cw, button{"c", "复制链接和提取码"}, button{"esc", "关闭"}))
		if m.notice != "" {
			style := aqua
			if m.failed {
				style = warn
			}
			body = append(body, text(style.Render(m.notice)))
		}
	default:
		body = append(body, text(muted.Render("持有链接和提取码的人可访问。")), line{},
			buttons(cw, button{"enter", "创建分享"}, button{"f", "全名"}, button{"esc", "取消"}))
	}
	return place(panel(title, body, pw, h), w, h)
}
