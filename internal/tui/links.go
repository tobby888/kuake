package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/atotto/clipboard"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/kuake/quarkdav/pkg/quark"
)

// Page 5: share-link transfer and magnet sniffing. This is a first cut; Codex
// restyles it. Behaviour:
//
//	s  paste share text -> resolve token + listing -> Enter saves selected
//	m  paste magnet URI -> cloud parses the torrent's REAL file list -> Enter
//	   transfers those files into "来自：BT磁力链下载" (scene offline_bt)
//	v  sniff clipboard for a magnet URI or share link
//
// Magnets are real transfers: the cloud resolves the magnet to its actual
// files and copies them into a sub-folder named after the torrent inside the
// BT folder. Nothing is uploaded as a text file and nothing is downloaded
// locally.
type linkTask int

const (
	linkIdle linkTask = iota
	linkShareLoading
	linkShareReady
	linkMagnetParsing
	linkMagnetReady
	linkSaving
	linkMagnetSaving
)

type linkState struct {
	client     *quark.Client
	task       linkTask
	cancel     context.CancelFunc
	share      *quark.ShareLink
	shareToken *quark.ShareToken
	detail     *quark.ShareDetail
	selected   map[string]bool
	cursor     int
	magnet     string
	parse      *quark.OfflineParse
	btDirFID   string
	btDirName  string
	status     string
	result     string
	updates    chan linkUpdate
}

type linkUpdate struct {
	status string
	done   bool
	err    error
	result string
}

type linkClipboardMsg struct {
	client *quark.Client
	text   string
	err    error
}

type shareLookupMsg struct {
	client *quark.Client
	link   quark.ShareLink
	token  *quark.ShareToken
	detail *quark.ShareDetail
	err    error
}

type shareSaveMsg struct {
	client *quark.Client
	links  int
	saved  int
	result *quark.ShareSaveResult
	err    error
}

type magnetParseMsg struct {
	client *quark.Client
	link   string
	parse  *quark.OfflineParse
	err    error
}

type magnetSaveMsg struct {
	client *quark.Client
	submit *quark.OfflineSubmit
	dir    string
	err    error
}

func (m *model) linkKey(key string) tea.Cmd {
	l := &m.links
	if l.cancel != nil && (l.task == linkShareLoading || l.task == linkSaving || l.task == linkMagnetParsing || l.task == linkMagnetSaving) {
		if key == "esc" {
			m.stopLinkWait()
		}
		return nil
	}
	switch key {
	case "s":
		return m.edit(shareLink, "")
	case "m":
		if m.client.IsOAuth() {
			m.say(magnetCookieHint, true)
			return nil
		}
		return m.edit(magnetLink, "")
	case "v":
		return m.sniffClipboard()
	case "esc":
		*l = linkState{}
		m.say("", false)
		return nil
	case "up", "k":
		m.linkMoveCursor(-1)
		return nil
	case "down", "j":
		m.linkMoveCursor(1)
		return nil
	case " ":
		if l.task == linkShareReady && l.detail != nil && l.cursor >= 0 && l.cursor < len(l.detail.List) {
			item := l.detail.List[l.cursor]
			l.selected[item.FID] = !m.linkSelected(item.FID)
		}
		return nil
	case "enter":
		switch l.task {
		case linkShareReady:
			return m.saveShareSelection()
		case linkMagnetReady:
			return m.saveMagnet()
		}
	}
	return nil
}

// stopLinkWait cancels local polling. An already-accepted cloud transfer is
// not undone; say so plainly so the user checks the BT folder.
func (m *model) stopLinkWait() {
	l := &m.links
	task := l.task
	if l.cancel != nil {
		l.cancel()
		l.cancel = nil
	}
	l.task, l.status, l.updates = linkIdle, "", nil
	if task == linkSaving {
		m.say("已停止等待，已提交的转存任务可能仍在进行", false)
	} else if task == linkMagnetSaving {
		m.say("已停止等待，已提交的磁力转存任务可能仍在进行，请到 BT 文件夹查看", false)
	} else {
		m.say("已取消转存操作", false)
	}
}

func (m *model) linkSelected(fid string) bool {
	if m.links.selected == nil {
		return true
	}
	v, ok := m.links.selected[fid]
	if !ok {
		return true
	}
	return v
}

func (m *model) linkMoveCursor(delta int) {
	l := &m.links
	if l.detail == nil {
		return
	}
	l.cursor = max(0, min(l.cursor+delta, len(l.detail.List)-1))
}

// ---- clipboard sniff ----

func (m *model) sniffClipboard() tea.Cmd {
	l := &m.links
	l.status = "正在读取剪贴板…"
	c := m.client
	return func() tea.Msg {
		text, err := clipboard.ReadAll()
		return linkClipboardMsg{client: c, text: text, err: err}
	}
}

func (m *model) handleClipboard(v linkClipboardMsg) tea.Cmd {
	if v.client != m.client {
		return nil
	}
	l := &m.links
	if v.err != nil {
		l.status = ""
		m.say("无法读取剪贴板，请手动输入链接", true)
		return nil
	}
	if mag := quark.ExtractMagnetLink(v.text); mag != "" {
		l.status = ""
		return m.parseMagnet(mag)
	}
	if links := quark.ParseShareLinks(v.text); len(links) > 0 {
		return m.startShareLookup(links[0])
	}
	l.status = ""
	m.say("剪贴板中没有磁力链接或夸克分享链接", true)
	return nil
}

// ---- share link ----

func (m *model) startShareLookup(link quark.ShareLink) tea.Cmd {
	ctx, cancel := context.WithCancel(m.ctx)
	l := &m.links
	c := m.client
	l.client = c
	l.task, l.cancel, l.share, l.status = linkShareLoading, cancel, &link, "正在解析分享链接…"
	l.shareToken, l.detail, l.magnet, l.parse = nil, nil, "", nil
	l.selected, l.cursor, l.result = nil, 0, ""
	return func() tea.Msg {
		tok, detail, err := c.LookupShare(ctx, link.PWDID, link.Passcode)
		return shareLookupMsg{client: c, link: link, token: tok, detail: detail, err: err}
	}
}

func shareLookupError(err error) string {
	if err == nil {
		return ""
	}
	var api *quark.APIError
	if errors.As(err, &api) {
		switch api.Code {
		case 41008:
			return "此分享需要提取码，请重新输入并在链接后附加 ?pwd=XXXX"
		case 41006, 41009, 41010, 41011, 41012, 41019, 41029, 41031:
			return fmt.Sprintf("分享不存在、已过期或无法访问 (code %d)", api.Code)
		case 41016, 41020:
			return "分享令牌已过期，请重新解析"
		}
	}
	return reason(err)
}

func (m *model) handleShareLookup(v shareLookupMsg) tea.Cmd {
	l := &m.links
	if v.client != m.client || l.task != linkShareLoading {
		return nil
	}
	if l.cancel != nil {
		l.cancel()
		l.cancel = nil
	}
	if v.err != nil {
		l.task, l.status = linkIdle, ""
		m.say(shareLookupError(v.err), true)
		return nil
	}
	l.share, l.shareToken, l.detail = &v.link, v.token, v.detail
	l.task = linkShareReady
	l.status = ""
	l.cursor = 0
	l.selected = map[string]bool{}
	m.say("", false)
	return nil
}

func (m *model) shareDestination() (fid, name string) {
	fid = folderID(m.browser.trail)
	name = m.browser.dir()
	if fid == "" {
		fid = "0"
	}
	return fid, name
}

func (m *model) saveShareSelection() tea.Cmd {
	l := &m.links
	if l.detail == nil || l.shareToken == nil {
		return nil
	}
	req := quark.ShareSaveRequest{
		PWDID:  l.share.PWDID,
		SToken: l.shareToken.SToken,
	}
	for _, item := range l.detail.List {
		if !m.linkSelected(item.FID) {
			continue
		}
		tok := item.Token()
		if item.FID == "" || (tok == "" && !m.client.IsOAuth()) {
			continue
		}
		req.FIDList = append(req.FIDList, item.FID)
		req.FIDTokenList = append(req.FIDTokenList, tok)
	}
	if len(req.FIDList) == 0 {
		m.say("请至少选择一个文件（空格键勾选）", true)
		return nil
	}
	destFID, _ := m.shareDestination()
	req.ToPdirFID = destFID
	ctx, cancel := context.WithCancel(m.ctx)
	l.task, l.cancel, l.status = linkSaving, cancel, "正在转存…"
	c := m.client
	n := len(req.FIDList)
	return func() tea.Msg {
		res, err := c.SaveShare(ctx, req)
		return shareSaveMsg{client: c, links: n, result: res, err: err}
	}
}

func (m *model) handleShareSave(v shareSaveMsg) tea.Cmd {
	l := &m.links
	if v.client != m.client || l.task != linkSaving {
		return nil
	}
	if l.cancel != nil {
		l.cancel()
		l.cancel = nil
	}
	if v.err != nil {
		l.task, l.status = linkShareReady, ""
		if v.result != nil && v.result.TaskID != "" && v.result.Status != 3 {
			// Losing contact while polling does not cancel an accepted save.
			// Drop the old selection so Enter cannot silently submit it twice.
			*l = linkState{}
			if v.result.Status == 4 {
				m.say("转存任务已暂停，请在夸克网盘中查看", true)
			} else {
				m.say("转存任务已提交，暂未确认结果，请先在夸克网盘中查看", true)
			}
			return nil
		}
		m.say("转存失败："+shareLookupError(v.err), true)
		return nil
	}
	saved := v.links
	if v.result != nil && len(v.result.SavedFIDs) > 0 {
		saved = len(v.result.SavedFIDs)
	}
	l.task, l.status = linkIdle, ""
	l.detail, l.shareToken, l.share = nil, nil, nil
	l.result = fmt.Sprintf("转存完成，共 %d 项", saved)
	m.say(l.result, false)
	return m.list(m.browser.trail, true, "")
}

// ---- magnet: transfer the magnet's REAL files into the BT folder ----

// btFolder is the official cloud path scene for "来自：BT磁力链下载".
const btFolder = "offline_bt"
const magnetCookieHint = "磁力转存需 Cookie，请按 1 再按 c 导入"

// parseMagnet asks the cloud to resolve the magnet into its real file list.
func (m *model) parseMagnet(link string) tea.Cmd {
	if m.client.IsOAuth() {
		m.say(magnetCookieHint, true)
		return nil
	}
	ctx, cancel := context.WithCancel(m.ctx)
	l := &m.links
	c := m.client
	l.client = c
	l.magnet, l.parse, l.detail, l.shareToken, l.share = link, nil, nil, nil, nil
	l.result = ""
	l.task, l.cancel = linkMagnetParsing, cancel
	l.status = "正在解析磁力链接（最长约 60 秒）…"
	return func() tea.Msg {
		parsed, err := c.ParseOfflineMagnetFull(ctx, link)
		return magnetParseMsg{client: c, link: link, parse: parsed, err: err}
	}
}

func magnetParseError(err error) string {
	switch {
	case errors.Is(err, quark.ErrOfflineTimeout):
		return "磁力链接解析超时，请稍后重试"
	case errors.Is(err, quark.ErrOfflineBlocked):
		return "夸克拒绝了磁力解析请求"
	case errors.Is(err, quark.ErrOfflineNoFiles):
		return "磁力链接中没有可转存的文件"
	}
	var api *quark.APIError
	if errors.As(err, &api) && api.Message != "" {
		return "磁力解析失败：" + trimNotice(api.Message, 160)
	}
	return "磁力解析失败：" + reason(err)
}

func (m *model) handleMagnetParse(v magnetParseMsg) tea.Cmd {
	if v.client != m.client {
		return nil
	}
	l := &m.links
	if l.task != linkMagnetParsing {
		return nil
	}
	if l.cancel != nil {
		l.cancel()
		l.cancel = nil
	}
	l.task, l.status = linkIdle, ""
	if v.err != nil {
		m.say(magnetParseError(v.err), true)
		return nil
	}
	if v.parse == nil || len(v.parse.SelectableFiles()) == 0 {
		m.say(magnetParseError(quark.ErrOfflineNoFiles), true)
		return nil
	}
	l.parse, v.parse.GapMS = v.parse, 0
	l.task = linkMagnetReady
	m.say("", false)
	return nil
}

// saveMagnet transfers the parsed real files into the official BT folder. It
// first resolves that folder, submits the selected file numbers, then reports
// progress over a channel until the cloud finishes.
func (m *model) saveMagnet() tea.Cmd {
	l := &m.links
	if l.parse == nil {
		m.say("请先解析磁力链接", true)
		return nil
	}
	files := l.parse.SelectableFiles()
	if len(files) == 0 {
		m.say(magnetParseError(quark.ErrOfflineNoFiles), true)
		return nil
	}
	ctx, cancel := context.WithCancel(m.ctx)
	updates := make(chan linkUpdate, 8)
	l.cancel, l.updates, l.task = cancel, updates, linkMagnetSaving
	l.status = "正在定位「来自：BT磁力链下载」文件夹…"
	c := m.client
	token, title := l.parse.Token, l.parse.Title
	nos := quark.FileNumbers(files)
	go func() {
		defer close(updates)
		send := func(u linkUpdate) {
			select {
			case updates <- u:
			case <-ctx.Done():
			}
		}
		dirFID, _, err := c.SaveToCloudDir(ctx, btFolder)
		if err != nil || dirFID == "" {
			send(linkUpdate{done: true, err: fmt.Errorf("找不到「来自：BT磁力链下载」文件夹: %w", err)})
			return
		}
		send(linkUpdate{status: "正在创建磁力转存任务…"})
		sub, err := c.SubmitOfflineMagnet(ctx, token, dirFID, title, nos)
		if err != nil {
			send(linkUpdate{done: true, err: err})
			return
		}
		send(linkUpdate{status: "已创建任务，夸克正在转存磁力文件…"})
		final, err := c.WaitOfflineTask(ctx, sub.TaskID, func(p quark.OfflineProgress) {
			if p.Progress > 0 {
				send(linkUpdate{status: fmt.Sprintf("磁力转存中 %d%%", p.Progress/10)})
			}
		})
		l.btDirFID, l.btDirName = dirFID, "来自：BT磁力链下载"
		_ = final
		if err != nil {
			send(linkUpdate{done: true, err: err})
			return
		}
		name := title
		if name == "" {
			name = files[0].FileName
		}
		send(linkUpdate{done: true, result: fmt.Sprintf("磁力转存完成：%s 已保存到「%s」", name, btFolderLabel)})
	}()
	return m.waitLink()
}

const btFolderLabel = "来自：BT磁力链下载"

func (m *model) waitLink() tea.Cmd {
	ch := m.links.updates
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		u, ok := <-ch
		if !ok {
			return linkUpdate{done: true}
		}
		return u
	}
}

func (m *model) handleLinkUpdate(u linkUpdate) tea.Cmd {
	l := &m.links
	if l.task != linkMagnetSaving {
		return nil
	}
	if u.status != "" {
		l.status = u.status
	}
	if !u.done {
		return m.waitLink()
	}
	if l.cancel != nil {
		l.cancel()
		l.cancel = nil
	}
	l.updates = nil
	l.task, l.status = linkIdle, ""
	if u.err != nil {
		if errors.Is(u.err, quark.ErrOfflineBlocked) {
			m.say("夸克拒绝了磁力转存请求（解析结果可能已失效，请重新解析）", true)
		} else if errors.Is(u.err, quark.ErrOfflineTimeout) {
			m.say("等待磁力转存任务超时，请在夸克网盘「来自：BT磁力链下载」中查看", true)
		} else {
			m.say("磁力转存失败："+reason(u.err), true)
		}
		return nil
	}
	l.result = u.result
	m.say(l.result, false)
	l.magnet, l.parse = "", nil
	// Refresh the listing; if the user is browsing the BT folder the new
	// torrent sub-folder shows up immediately.
	return m.list(m.browser.trail, true, "")
}

// ---- view ----

func (m *model) linksView(w, h int) []line {
	l := &m.links
	pw := min(w, 76)
	cw := pw - 4
	title := "转存  ·  分享链接与磁力"
	body := []line{{}}
	actions := buttons(cw, button{"s", "转存分享链接"}, button{"m", "转存磁力链接"}, button{"v", "嗅探剪贴板"})
	status := l.status
	if status == "" {
		status = l.result
	}
	switch l.task {
	case linkShareLoading:
		body = append(body, text(aqua.Render("正在解析分享链接…")), line{})
	case linkMagnetParsing:
		body = append(body, text(aqua.Render("正在解析磁力链接（最长约 60 秒）…")), line{})
	case linkSaving:
		body = append(body, text(aqua.Render("正在转存到网盘…")), line{})
	case linkMagnetSaving:
		body = append(body, text(aqua.Render("正在转存磁力文件到「来自：BT磁力链下载」…")), line{})
	case linkShareReady:
		title = "转存  ·  分享预览"
		if l.detail != nil {
			head := strings.TrimSpace(l.detail.Title)
			if head == "" {
				head = "分享文件"
			}
			body = append(body, text(bold.Render(cut(clean(head), cw))), sides(text(muted.Render(fmt.Sprintf("共 %d 项", len(l.detail.List)))), buttons(cw, button{" ", "勾选/取消"}, button{"enter", "转存选中文件"}), cw), rule(cw), line{})
			rows := max(1, h-11)
			start := l.cursor / rows * rows
			for i := start; i < len(l.detail.List) && i < start+rows; i++ {
				item := l.detail.List[i]
				icon, color := "·", muted
				if item.IsDir() {
					icon, color = "▸", blue
				} else if isVideo(item.FileName) {
					icon, color = "▶", aqua
				}
				mark := "[x]"
				if !m.linkSelected(item.FID) {
					mark = "[ ]"
				}
				name := fileLabel(clean(item.FileName), cw-16)
				extra := size(item.Size)
				label := fmt.Sprintf("%s %s %s", mark, icon, name)
				row := "  " + color.Render(label) + muted.Render("  "+extra)
				if i == l.cursor {
					row = badge.Render(" " + fit(fmt.Sprintf("%s %s %s", mark, icon, name), cw-14) + extra + " ")
				}
				body = append(body, indexed("shareRow", i, row))
			}
		}
		if l.share != nil {
			_, destName := m.shareDestination()
			body = append(body, line{}, sides(text(muted.Render("目标  "+cut(clean(destName), cw-8))), buttons(cw, button{"esc", "清空"}), cw))
		}
		actions = line{}
	case linkMagnetReady:
		title = "转存磁力  ·  确认真实文件"
		p := l.parse
		files := p.SelectableFiles()
		head := strings.TrimSpace(p.Title)
		if head == "" {
			head = files[0].FileName
		}
		body = append(body, sides(text(bold.Render(cut(clean(head), cw-10))), buttons(cw, button{"enter", "转存到 BT 文件夹"}), cw), rule(cw), line{})
		rows := max(1, h-14)
		for i, f := range files {
			if i >= rows {
				body = append(body, text(muted.Render(fmt.Sprintf("… 以及另外 %d 个文件", len(files)-i))))
				break
			}
			body = append(body, text(fmt.Sprintf("  · %s  %s", fileLabel(clean(f.FileName), cw-22), muted.Render(size(f.Size)))))
		}
		body = append(body, line{}, text("夸克会把磁力里的真实文件转存到网盘"), text(bold.Render("「"+btFolderLabel+"」")+" 下以种子命名的文件夹。"))
		body = append(body, line{}, text(muted.Render("共 "+size(p.Total)+"  ·  不是文本文件；不下载到本机。")))
		actions = buttons(cw, button{"enter", "转存到 BT 文件夹"}, button{"esc", "清空"})
	default:
		if m.client.IsOAuth() {
			title = "转存  ·  官方 OAuth"
			body = append(body,
				text("可转存夸克分享链接到当前网盘目录。"), line{},
				text(muted.Render("磁力转存需要 Cookie 登录。")),
				hot("1", blue.Render("1  前往账号页，按 c 导入 Cookie")))
			actions = buttons(cw, button{"s", "转存分享链接"}, button{"v", "嗅探剪贴板"})
			break
		}
		body = append(body, text("把夸克分享链接或磁力链接交给这里："), line{})
		body = append(body, text("  "+blue.Render("s")+muted.Render("  输入分享链接（可带提取码 ?pwd=XXXX）")))
		body = append(body, text("  "+blue.Render("m")+muted.Render("  输入 magnet:?xt=urn:btih:… 磁力链接，转存真实文件到 BT 文件夹")))
		body = append(body, text("  "+blue.Render("v")+muted.Render("  嗅探剪贴板里的磁力或分享链接")))
		body = append(body, line{}, text(muted.Render("分享转存目标默认为「文件」页当前打开的目录；磁力文件固定转存到「"+btFolderLabel+"」。")))
		if l.magnet != "" {
			body = append(body, line{}, text(muted.Render("最近磁力  "+tail(l.magnet, cw-10))))
		}
	}
	if status != "" {
		body = append(body, line{}, text(aqua.Render("· "+cut(clean(status), cw-4))))
	}
	if m.notice != "" && m.failed {
		body = append(body, line{}, text(warn.Render(cut(clean(m.notice), cw))))
	}
	if actions.text != "" {
		body = append(body, line{}, actions)
	}
	return place(panel(title, body, pw, h), w, h)
}
