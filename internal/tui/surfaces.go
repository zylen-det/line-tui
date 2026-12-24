package tui

import (
	"fmt"
	"image"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/kongesque/line-cli/internal/backend"
	"github.com/kongesque/line-cli/pkg/line"
)

type msgLineRow struct {
	msgIdx int
	text   string
}

func (m *AppModel) View() tea.View {
	v := tea.NewView("")
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.WindowTitle = "line-tui"

	if m.width <= 0 || m.height <= 0 {
		return v
	}

	layout := ComputeLayout(m.width, m.height, m.detailsOpen, m.focus)
	if layout.Mode == LayoutTooSmall {
		msg := fmt.Sprintf("Terminal too small (%dx%d). Need at least %dx%d.", m.width, m.height, minimumWidth, minimumHeight)
		styles := stylesFor(false)
		v.SetContent(lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, styles.Muted.Render(msg)))
		return v
	}

	dimBase := m.modal != ModalNone
	styles := stylesFor(dimBase)
	modalStyles := stylesFor(false)

	statusStr := m.renderStatusBar(layout.Status, styles)

	var panes []string
	if !layout.Chats.Empty() {
		panes = append(panes, m.renderChatsPane(layout.Chats, styles))
	}
	if !layout.Conversation.Empty() {
		panes = append(panes, m.renderConversationPane(layout.Conversation, styles))
	}
	if !layout.Details.Empty() {
		panes = append(panes, m.renderDetailsPane(layout.Details, styles))
	}

	body := ""
	if len(panes) == 1 {
		body = panes[0]
	} else if len(panes) > 1 {
		body = lipgloss.JoinHorizontal(lipgloss.Top, panes...)
	}
	base := lipgloss.JoinVertical(lipgloss.Left, statusStr, body)

	if m.modal == ModalNone && m.toast == "" {
		v.SetContent(base)
		return v
	}

	// Overlay modal and/or toast using at most 3 layers total.
	root := lipgloss.NewLayer(base).X(0).Y(0).Z(0)
	if m.modal != ModalNone {
		if ml := m.renderModalLayer(modalStyles); ml != nil {
			root.AddLayers(ml)
		}
	}
	if m.toast != "" {
		root.AddLayers(m.renderToastLayer(modalStyles))
	}
	v.SetContent(lipgloss.NewCompositor(root).Render())
	return v
}

func (m *AppModel) renderStatusBar(rect image.Rectangle, styles renderStyles) string {
	if rect.Empty() {
		return ""
	}
	w := rect.Dx()
	brand := "line-tui"
	conn := connectionText(int(m.connection))

	cs := styles.Muted
	switch m.connection {
	case backend.ConnectionOnline:
		cs = styles.Accent
	case backend.ConnectionOffline:
		cs = styles.Error
	case backend.ConnectionReconnecting:
		cs = styles.Warning
	}

	title := "Chats"
	if ac := m.activeChat(); ac != nil && ac.Title != "" {
		title = ac.Title
	}

	brandW := displayWidth(brand)
	connW := displayWidth(conn)
	leftEdge := 1 + brandW + 2
	rightEdge := w - connW - 2
	titleW := displayWidth(title)
	titleX := max(leftEdge, centeredX(w, titleW))

	var b strings.Builder
	b.Grow(w * 2)
	b.WriteByte(' ')
	b.WriteString(styles.Accent.Render(brand))
	pos := 1 + brandW

	if titleX < rightEdge {
		avail := rightEdge - titleX
		clipped := ansi.Truncate(title, avail, "")
		cw := displayWidth(clipped)
		if titleX > pos {
			b.WriteString(strings.Repeat(" ", titleX-pos))
			pos = titleX
		}
		b.WriteString(styles.Base.Render(clipped))
		pos += cw
	}

	connX := w - connW - 1
	if connX > pos {
		b.WriteString(strings.Repeat(" ", connX-pos))
		pos = connX
	}
	if pos < w-1 {
		b.WriteString(cs.Render(conn))
		pos += connW
	}
	if pos < w {
		b.WriteString(strings.Repeat(" ", w-pos))
	}
	return b.String()
}

func (m *AppModel) renderChatsPane(rect image.Rectangle, styles renderStyles) string {
	title := "Chats"
	if strings.TrimSpace(m.chatFilter) != "" {
		title = fmt.Sprintf("Chats (%s)", m.chatFilter)
	}
	inner := rect.Inset(1)
	if inner.Empty() {
		return framePane(title, "", m.focus == FocusChats, rect.Dx(), rect.Dy(), nil, styles)
	}

	w := inner.Dx()
	h := inner.Dy()
	lines := make([]string, 0, h)
	chats := m.visibleChats()

	switch {
	case m.chatsErr != "":
		lines = append(lines, renderLine(styles.Error, m.chatsErr, w))
		if len(chats) == 0 {
			return framePane(title, "", m.focus == FocusChats, rect.Dx(), rect.Dy(), lines, styles)
		}
	case m.chatsLoading && len(chats) == 0:
		lines = append(lines, renderLine(styles.Muted, "Loading chats...", w))
		return framePane(title, "", m.focus == FocusChats, rect.Dx(), rect.Dy(), lines, styles)
	case m.chatsLoaded && len(chats) == 0:
		lines = append(lines, renderLine(styles.Muted, "No chats", w))
		return framePane(title, "", m.focus == FocusChats, rect.Dx(), rect.Dy(), lines, styles)
	}

	const rowH = 2
	capacity := max(0, (h-len(lines))/rowH)
	if capacity == 0 {
		return framePane(title, "", m.focus == FocusChats, rect.Dx(), rect.Dy(), lines, styles)
	}

	start := 0
	if m.chatFocusIdx >= capacity {
		start = m.chatFocusIdx - capacity + 1
	}

	for i := start; i < min(len(chats), start+capacity); i++ {
		c := chats[i]
		isSelected := i == m.chatFocusIdx || c.ID == m.activeChatID

		ts := formatChatTimestamp(c.LastMessageAt)
		badge := ""
		if c.UnreadCount > 0 {
			badge = fmt.Sprintf(" (%d)", c.UnreadCount)
		}
		rightText := ts + badge
		rightW := displayWidth(rightText)
		titleW := max(1, w-rightW-1)
		titleStr := ansi.Truncate(c.Title, titleW, "…")

		tStyle := styles.Emphasis
		tsStyle := styles.Muted
		bStyle := styles.Accent
		pStyle := styles.Muted
		bgStyle := styles.Panel
		if isSelected {
			tStyle = styles.SelectedEmphasis
			tsStyle = styles.SelectedMuted
			bStyle = styles.SelectedAccent
			pStyle = styles.SelectedMuted
			bgStyle = styles.Selected
		}

		// Line 1: title + gap + timestamp + unread badge
		var l1 strings.Builder
		l1.WriteString(tStyle.Render(titleStr))
		tw := displayWidth(titleStr)
		gap := max(0, w-tw-rightW)
		if gap > 0 {
			l1.WriteString(bgStyle.Render(strings.Repeat(" ", gap)))
		}
		if ts != "" {
			l1.WriteString(tsStyle.Render(ts))
		}
		if badge != "" {
			l1.WriteString(bStyle.Render(badge))
		}
		lines = append(lines, l1.String())

		// Line 2: preview
		if len(lines) < h {
			prev := strings.ReplaceAll(c.LastMessage, "\n", " ")
			if prev == "" {
				switch c.Kind {
				case backend.ChatGroup:
					prev = "Group"
				case backend.ChatRoom:
					prev = "Room"
				default:
					prev = "Direct chat"
				}
			}
			lines = append(lines, renderLine(pStyle, prev, w))
		}
	}

	return framePane(title, "", m.focus == FocusChats, rect.Dx(), rect.Dy(), lines, styles)
}

func (m *AppModel) renderConversationPane(rect image.Rectangle, styles renderStyles) string {
	title := "Conversation"
	if ac := m.activeChat(); ac != nil && ac.Title != "" {
		title = ac.Title
	}
	rightBadge := ""
	if m.activeChatID != "" && !m.detailsOpen && rect.Dx() >= 4 {
		rightBadge = "ⓘ"
	}
	focused := m.focus == FocusConversation || m.focus == FocusComposer
	inner := rect.Inset(1)
	if inner.Empty() {
		return framePane(title, rightBadge, focused, rect.Dx(), rect.Dy(), nil, styles)
	}

	w := inner.Dx()
	h := inner.Dy()

	if m.activeChatID == "" {
		lines := make([]string, h)
		msg := "Select a chat to start messaging"
		mw := min(w, displayWidth(msg))
		lines[h/2] = strings.Repeat(" ", centeredX(w, mw)) + renderLine(styles.Muted, msg, mw)
		return framePane(title, rightBadge, focused, rect.Dx(), rect.Dy(), lines, styles)
	}

	compH := 3
	if m.replyTarget != nil && m.replyTarget.ChatID == m.activeChatID {
		compH = 4
	}
	compH = min(compH, max(1, h-2))
	histH := max(0, h-compH)

	lines := make([]string, 0, h)

	// History area
	if histH > 0 {
		errLines := 0
		if errStr := m.historyErr[m.activeChatID]; errStr != "" {
			lines = append(lines, renderLine(styles.Error, errStr, w))
			errLines = 1
		}
		availH := max(0, histH-errLines)
		msgs := m.messages[m.activeChatID]
		if len(msgs) == 0 {
			emptyText := "No messages"
			if m.historyLoading[m.activeChatID] {
				emptyText = "Loading messages..."
			}
			ew := min(w, displayWidth(emptyText))
			for r := 0; r < availH; r++ {
				if r == availH/2 {
					lines = append(lines, strings.Repeat(" ", centeredX(w, ew))+renderLine(styles.Muted, emptyText, ew))
				} else {
					lines = append(lines, "")
				}
			}
		} else {
			histLines := m.renderVisibleMessages(m.activeChatID, msgs, w, availH, styles)
			padTop := max(0, availH-len(histLines))
			for r := 0; r < padTop; r++ {
				lines = append(lines, "")
			}
			lines = append(lines, histLines...)
		}
	}

	// Composer area
	if compH > 0 {
		lines = append(lines, m.renderComposerLines(w, compH, styles)...)
	}

	return framePane(title, rightBadge, focused, rect.Dx(), rect.Dy(), lines, styles)
}

func (m *AppModel) wrapMessageBody(chatID string, msg backend.Message, bodyW int) []string {
	if m.msgWrapCache == nil {
		m.msgWrapCache = make(map[string]*chatWrapCache)
	}
	cc := m.msgWrapCache[chatID]
	if cc == nil || cc.width != bodyW {
		cc = &chatWrapCache{width: bodyW, entries: make(map[string]cachedWrap)}
		m.msgWrapCache[chatID] = cc
	}
	if entry, ok := cc.entries[msg.ID]; ok && entry.text == msg.Text && entry.sendState == msg.SendState {
		return entry.lines
	}

	bodyText := msg.Text
	switch msg.SendState {
	case backend.SendPending:
		bodyText += " ⏳"
	case backend.SendFailed:
		bodyText += " ✗"
	}
	wrapped := wrapText(bodyText, bodyW)
	cc.entries[msg.ID] = cachedWrap{
		text:      msg.Text,
		sendState: msg.SendState,
		lines:     wrapped,
	}
	return wrapped
}

func (m *AppModel) messageHeight(chatID string, msgs []backend.Message, idx int, bodyW int) int {
	msg := msgs[idx]
	h := 2 // reserved top + bottom border rows (telegram-tui style, no layout jump)
	if idx == 0 || msgs[idx-1].SenderMID != msg.SenderMID {
		h++
	}
	if msg.ReplyToID != "" {
		h++
	}
	h += len(m.wrapMessageBody(chatID, msg, bodyW))
	if len(msg.Reactions) > 0 {
		h++
	}
	return h
}

func (m *AppModel) renderSingleMessage(
	chatID string,
	msgs []backend.Message,
	idx int,
	w, bodyW int,
	selected bool,
	styles renderStyles,
) []string {
	msg := msgs[idx]
	bodyLines := m.wrapMessageBody(chatID, msg, bodyW)
	innerW := max(1, w-2)

	out := make([]string, 0, 4+len(bodyLines))

	var lBar, rBar string
	if selected && w >= 4 {
		out = append(out, styles.FocusedBorder.Render("╭"+strings.Repeat("─", innerW)+"╮"))
		lBar = styles.FocusedBorder.Render("│")
		rBar = styles.FocusedBorder.Render("│")
	} else {
		out = append(out, "")
		if w >= 4 {
			lBar = " "
			rBar = " "
		}
	}

	wrapRow := func(content string) string {
		if w < 4 {
			return fitLine(content, w)
		}
		return lBar + " " + fitLine(content, bodyW) + " " + rBar
	}

	if idx == 0 || msgs[idx-1].SenderMID != msg.SenderMID {
		senderName := msg.SenderName
		if senderName == "" {
			senderName = msg.SenderMID
		}
		ts := msg.SentAt.Local().Format("15:04")
		lock := ""
		if msg.Encrypted {
			lock = " 🔒"
		}
		header := styles.senderStyle(msg.SenderAccentID).Render(senderName) + styles.Muted.Render(" "+ts+lock)
		out = append(out, wrapRow(header))
	}

	if msg.ReplyToID != "" {
		out = append(out, wrapRow(styles.Muted.Render("↳ Reply to #"+msg.ReplyToID)))
	}

	textStyle := styles.Base
	if msg.Kind == "unreadable" || msg.Kind == "unsupported" {
		textStyle = styles.Warning
	} else if msg.SendState == backend.SendFailed {
		textStyle = styles.Error
	}
	for _, wl := range bodyLines {
		out = append(out, wrapRow(textStyle.Render(wl)))
	}

	if len(msg.Reactions) > 0 {
		var parts []string
		for _, r := range msg.Reactions {
			chip := fmt.Sprintf("[%s %d]", r.Emoji, r.Count)
			if r.Chosen {
				parts = append(parts, styles.Accent.Render(chip))
			} else {
				parts = append(parts, styles.Muted.Render(chip))
			}
		}
		out = append(out, wrapRow(strings.Join(parts, " ")))
	}

	if selected && w >= 4 {
		out = append(out, styles.FocusedBorder.Render("╰"+strings.Repeat("─", innerW)+"╯"))
	} else {
		out = append(out, "")
	}
	return out
}

// renderVisibleMessages renders only the messages overlapping the visible viewport,
// walking backwards from the newest message and stopping once the viewport is filled.
func (m *AppModel) renderVisibleMessages(chatID string, msgs []backend.Message, w, h int, styles renderStyles) []string {
	if h <= 0 || w <= 0 || len(msgs) == 0 {
		return nil
	}
	bodyW := max(1, w-4)
	if w < 4 {
		bodyW = w
	}

	m.msgHistHeight = h

	// Ensure focused message is visible if requested.
	if m.ensureFocusVisible && m.msgFocusIdx >= 0 && m.msgFocusIdx < len(msgs) {
		below := 0
		for i := len(msgs) - 1; i > m.msgFocusIdx; i-- {
			below += m.messageHeight(chatID, msgs, i, bodyW)
		}
		focusH := m.messageHeight(chatID, msgs, m.msgFocusIdx, bodyW)
		if below < m.msgScroll {
			m.msgScroll = below
		} else if below+focusH > m.msgScroll+h {
			m.msgScroll = below + focusH - min(h, focusH)
		}
		m.ensureFocusVisible = false
	}

	// Walk backwards from newest message, collecting only messages that overlap [msgScroll, msgScroll+h).
	targetEnd := m.msgScroll + h
	acc := 0
	var chunks [][]string
	oldestIdx := len(msgs) - 1
	for i := len(msgs) - 1; i >= 0; i-- {
		mh := m.messageHeight(chatID, msgs, i, bodyW)
		msgBottom := acc
		msgTop := acc + mh
		acc = msgTop
		oldestIdx = i

		if msgTop <= m.msgScroll {
			continue
		}
		if msgBottom >= targetEnd {
			break
		}
		rendered := m.renderSingleMessage(chatID, msgs, i, w, bodyW, i == m.msgFocusIdx, styles)
		chunks = append(chunks, rendered)
		if msgTop >= targetEnd {
			break
		}
	}
	m.oldestVisibleMsgIdx = oldestIdx

	// Optional top banner when the oldest loaded message is in view.
	var banner string
	if oldestIdx == 0 && acc < targetEnd {
		if m.historyLoading[chatID] {
			banner = renderLine(styles.Muted, "Loading older messages...", w)
		} else if !m.historyExhausted[chatID] && m.historyCursor[chatID] != "" {
			banner = renderLine(styles.Muted, "↑ Scroll up to load older messages", w)
		}
	}

	// Flatten chunks in chronological order.
	totalCollected := 0
	for _, c := range chunks {
		totalCollected += len(c)
	}
	flat := make([]string, 0, totalCollected+1)
	if banner != "" {
		flat = append(flat, banner)
	}
	for i := len(chunks) - 1; i >= 0; i-- {
		flat = append(flat, chunks[i]...)
	}

	// Clamp scroll if user scrolled past the top of all messages.
	if oldestIdx == 0 {
		totalAll := acc
		if banner != "" {
			totalAll++
		}
		maxScroll := max(0, totalAll-h)
		if m.msgScroll > maxScroll {
			m.msgScroll = maxScroll
		}
	}

	// Slice exact visible window from bottom of flat.
	// Note: acc is the distance from bottom of msgs[len-1] to top of oldest rendered chunk.
	// Lines below our collected chunks = acc - totalCollected (when chunks stopped early? No:
	// we only skipped messages with msgTop <= m.msgScroll, so skippedBelow = acc - totalCollected if banner=="").
	skippedBelow := 0
	if len(chunks) > 0 {
		// Recompute exact lines skipped below the newest collected chunk:
		// acc at break was the top of the oldest collected chunk, so
		// total lines from bottom of msgs[len-1] to top of flat is acc (+1 if banner).
		// Wait: we skipped messages with msgTop <= m.msgScroll, whose sum of heights is:
		sumCollected := 0
		for _, c := range chunks {
			sumCollected += len(c)
		}
		if banner != "" {
			sumCollected++
		}
		// Any lines above targetEnd were NOT collected (we broke), and any lines below m.msgScroll were skipped.
		// Since we stopped at the first chunk with msgTop >= targetEnd, total from bottom to top of flat is acc (or acc+1 with banner).
		// Wait: if we didn't break early (oldestIdx==0), acc is total. If we broke early, acc is top of oldest collected chunk.
		// In BOTH cases, the bottom of `flat` sits at `skippedBelow = acc - sumCollected` (without banner) from the very bottom!
		// Wait: if banner != "", oldestIdx == 0, so skippedBelow is simply acc - (sumCollected - 1).
		noBanner := sumCollected
		if banner != "" {
			noBanner--
		}
		skippedBelow = max(0, acc-noBanner)
	}

	localScroll := max(0, m.msgScroll-skippedBelow)
	end := max(0, len(flat)-localScroll)
	start := max(0, end-h)
	return flat[start:end]
}

func (m *AppModel) renderComposerLines(w, compH int, styles renderStyles) []string {
	lines := make([]string, 0, compH)
	lines = append(lines, styles.Border.Render(strings.Repeat("─", w)))

	if m.replyTarget != nil && m.replyTarget.ChatID == m.activeChatID && len(lines) < compH {
		banner := fmt.Sprintf("Reply to %s: %s", m.replyTarget.SenderName, strings.ReplaceAll(m.replyTarget.Text, "\n", " "))
		cancelLabel := "[×]"
		cancelW := displayWidth(cancelLabel)
		leftW := max(1, w-cancelW-1)
		lines = append(lines, renderLine(styles.Muted, banner, leftW)+" "+styles.Accent.Render(cancelLabel))
	}

	remH := compH - len(lines)
	if remH <= 0 {
		return lines
	}

	fileBtn := "[File]"
	sendBtn := "[Send]"
	btnsW := displayWidth(fileBtn) + 1 + displayWidth(sendBtn)
	inputW := max(8, w-btnsW-1)

	m.composer.SetWidth(inputW)
	m.composer.SetHeight(remH)
	compRows := strings.Split(m.composer.View(), "\n")
	btns := styles.Muted.Render(fileBtn) + " " + styles.Accent.Render(sendBtn)

	for r := 0; r < remH; r++ {
		row := ""
		if r < len(compRows) {
			row = compRows[r]
		}
		if r == 0 {
			lines = append(lines, fitLine(row, inputW)+" "+btns)
		} else {
			lines = append(lines, fitLine(row, w))
		}
	}
	return lines
}

func (m *AppModel) renderDetailsPane(rect image.Rectangle, styles renderStyles) string {
	rightBadge := ""
	if rect.Dx() >= 3 {
		rightBadge = "×"
	}
	inner := rect.Inset(1)
	if inner.Empty() {
		return framePane("Info", rightBadge, m.focus == FocusDetails, rect.Dx(), rect.Dy(), nil, styles)
	}

	w := inner.Dx()
	h := inner.Dy()
	ac := m.activeChat()
	if ac == nil {
		lines := make([]string, h)
		msg := "No conversation"
		mw := min(w, displayWidth(msg))
		lines[h/2] = strings.Repeat(" ", centeredX(w, mw)) + renderLine(styles.Muted, msg, mw)
		return framePane("Info", rightBadge, m.focus == FocusDetails, rect.Dx(), rect.Dy(), lines, styles)
	}

	lines := make([]string, 0, h)
	avW := min(10, w)
	avH := min(4, h)
	avPad := strings.Repeat(" ", centeredX(w, avW))
	initial := "?"
	if ac.Title != "" {
		initial = strings.ToUpper(ansi.Truncate(ac.Title, 2, ""))
	}
	avBox := lipgloss.NewStyle().
		Width(avW).Height(avH).
		Align(lipgloss.Center, lipgloss.Center).
		Background(rgba(senderPalette[int(ac.AccentColorID)%7])).
		Foreground(rgba(rgb{15, 18, 22})).
		Bold(true).
		Render(initial)
	for _, row := range strings.Split(avBox, "\n") {
		if len(lines) >= h {
			break
		}
		lines = append(lines, avPad+row)
	}
	if len(lines) < h {
		lines = append(lines, "")
	}
	if len(lines) < h {
		tw := min(w, displayWidth(ac.Title))
		lines = append(lines, strings.Repeat(" ", centeredX(w, tw))+renderLine(styles.Emphasis, ac.Title, tw))
	}
	if len(lines) < h {
		kindStr := "Direct Chat"
		if ac.Kind == backend.ChatGroup {
			kindStr = "Group"
		} else if ac.Kind == backend.ChatRoom {
			kindStr = "Room"
		}
		kw := min(w, displayWidth(kindStr))
		lines = append(lines, strings.Repeat(" ", centeredX(w, kw))+renderLine(styles.Muted, kindStr, kw))
	}
	if len(lines) < h {
		lines = append(lines, "")
	}

	if d := m.details[ac.ID]; d != nil && len(d.Members) > 0 && len(lines) < h {
		lines = append(lines, renderLine(styles.Accent, fmt.Sprintf("Members (%d)", len(d.Members)), w))
		for _, mem := range d.Members {
			if len(lines) >= h {
				break
			}
			label := "  " + mem.Name
			if mem.IsCurrent {
				label += " (you)"
			}
			lines = append(lines, renderLine(styles.Base, label, w))
		}
	} else if m.detailsLoading && len(lines) < h {
		lines = append(lines, renderLine(styles.Muted, "Loading details...", w))
	}

	return framePane("Info", rightBadge, m.focus == FocusDetails, rect.Dx(), rect.Dy(), lines, styles)
}

func (m *AppModel) renderModalLayer(styles renderStyles) *lipgloss.Layer {
	switch m.modal {
	case ModalAuth:
		return m.buildAuthModal(styles)
	case ModalMessageActions:
		return m.buildListModal("Message Actions", []string{
			"r  Reply",
			"a  React",
			"y  Copy text",
			"v  Download attachment",
			"D  Unsend (own message)",
		}, styles)
	case ModalReactionPicker:
		var items []string
		for _, rt := range []int{2, 3, 4, 5, 6, 7} {
			items = append(items, fmt.Sprintf("%s  %s", line.PredefinedReactionEmoji[rt], line.PredefinedReactionName[rt]))
		}
		items = append(items, "x  Remove reaction")
		return m.buildListModal("React", items, styles)
	case ModalFileSend:
		return m.buildInputModal("Send File (max 20 MiB)", m.fileInput.View(), "Enter to send • Esc to cancel", styles)
	case ModalChatSearch:
		return m.buildInputModal("Search Chats", m.searchInput.View(), "Type to filter • Enter to apply • Esc to close", styles)
	}
	return nil
}

func (m *AppModel) buildAuthModal(styles renderStyles) *lipgloss.Layer {
	msgWidth := max(24, min(64, m.width-10))
	appendAuthMessage := func(body []string) []string {
		if m.auth.Message == "" {
			return body
		}
		st := styles.Muted
		if m.auth.State == backend.AuthError {
			st = styles.Error
		}
		for _, line := range wrapText(m.auth.Message, msgWidth) {
			body = append(body, st.Render(line))
		}
		return body
	}

	var body []string
	if m.authModeQR {
		body = append(body, styles.Emphasis.Render("Scan QR code with LINE on your phone"))
		body = append(body, "")
		if m.auth.QRURL != "" {
			if qrRows, err := renderQRHalfBlocks(m.auth.QRURL); err == nil {
				body = append(body, qrRows...)
			} else {
				for _, line := range wrapText("QR render failed: "+err.Error(), msgWidth) {
					body = append(body, styles.Error.Render(line))
				}
			}
		} else {
			body = append(body, styles.Muted.Render("Requesting QR code from LINE..."))
		}
		body = append(body, "")
		if m.auth.PIN != "" {
			body = append(body, styles.Accent.Render("PIN: "+m.auth.PIN))
		}
		body = appendAuthMessage(body)
		body = append(body, "")
		for _, line := range wrapText("[Tab] Email/Password login  •  [r] Refresh QR  •  [Ctrl+C] Quit", msgWidth) {
			body = append(body, styles.Muted.Render(line))
		}
	} else {
		body = append(body, styles.Emphasis.Render("Sign in with Email & Password"))
		body = append(body, "")
		body = append(body, m.emailInput.View())
		body = append(body, m.passwordInput.View())
		body = append(body, "")
		if m.auth.PIN != "" {
			body = append(body, styles.Accent.Render("Verification PIN: "+m.auth.PIN))
		}
		body = appendAuthMessage(body)
		body = append(body, "")
		for _, line := range wrapText("[↑/↓] Switch field  •  [Enter] Sign in  •  [Tab] QR login", msgWidth) {
			body = append(body, styles.Muted.Render(line))
		}
	}

	boxW := min(max(12, m.width-4), 72)
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(rgba(focusedBorderColor)).
		Background(rgba(panelColor)).
		Padding(1, 2).
		Width(boxW).
		MaxWidth(boxW).
		Render(strings.Join(body, "\n"))

	bw := lipgloss.Width(box)
	bh := lipgloss.Height(box)
	return lipgloss.NewLayer(box).X(max(0, (m.width-bw)/2)).Y(max(0, (m.height-bh)/2)).Z(1)
}

func (m *AppModel) buildListModal(title string, items []string, styles renderStyles) *lipgloss.Layer {
	maxW := displayWidth(title) + 4
	for _, it := range items {
		maxW = max(maxW, displayWidth(it)+4)
	}
	w := min(m.width-4, max(32, maxW))
	h := min(m.height-4, len(items)+4)
	innerW := max(1, w-2)

	lines := make([]string, 0, len(items))
	for i, it := range items {
		if i >= max(1, h-2) {
			break
		}
		st := styles.Base
		if i == m.modalIdx {
			st = styles.Selected
		}
		lines = append(lines, renderLine(st, " "+it, innerW))
	}
	box := framePane(title, "", true, w, h, lines, styles)
	return lipgloss.NewLayer(box).X(max(0, (m.width-w)/2)).Y(max(0, (m.height-h)/2)).Z(1)
}

func (m *AppModel) buildInputModal(title, inputView, hint string, styles renderStyles) *lipgloss.Layer {
	w := min(m.width-4, 56)
	h := 6
	innerW := max(1, w-2)
	lines := []string{
		inputView,
		"",
		renderLine(styles.Muted, hint, innerW),
	}
	box := framePane(title, "", true, w, h, lines, styles)
	return lipgloss.NewLayer(box).X(max(0, (m.width-w)/2)).Y(max(0, (m.height-h)/2)).Z(1)
}

func (m *AppModel) renderToastLayer(styles renderStyles) *lipgloss.Layer {
	st := styles.Accent
	if m.toastIsErr {
		st = styles.Error
	}
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(st.GetForeground()).
		Background(rgba(panelColor)).
		Padding(0, 1).
		Render(st.Render(ansi.Truncate(m.toast, max(10, m.width-8), "…")))
	bw := lipgloss.Width(box)
	return lipgloss.NewLayer(box).X(max(0, m.width-bw-2)).Y(1).Z(2)
}
