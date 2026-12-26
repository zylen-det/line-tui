package tui

import (
	"fmt"
	"hash/fnv"
	"image"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/zylen-det/line-tui/internal/backend"
	"github.com/zylen-det/line-tui/pkg/line"
)

func (m *AppModel) View() tea.View {
	v := tea.NewView("")
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.WindowTitle = "line-tui"

	m.lastPlacements = nil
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
	var placements []inlinePlacement
	var histRect image.Rectangle
	if !layout.Chats.Empty() {
		panes = append(panes, m.renderChatsPane(layout.Chats, styles))
	}
	if !layout.Conversation.Empty() {
		convStr, convPlacements, hr := m.renderConversationPane(layout.Conversation, styles)
		panes = append(panes, convStr)
		placements = convPlacements
		histRect = hr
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

	var modalRect, toastRect image.Rectangle
	var viewerPlacements []inlinePlacement
	content := base
	if m.modal != ModalNone || m.toast != "" {
		// Overlay modal and/or toast using at most 3 layers total.
		root := lipgloss.NewLayer(base).X(0).Y(0).Z(0)
		if m.modal != ModalNone {
			switch m.modal {
			case ModalImageViewer:
				ml, mr, vp := m.buildImageViewerModal(modalStyles)
				if ml != nil {
					root.AddLayers(ml)
					modalRect = mr
					viewerPlacements = vp
				}
			case ModalStickerPicker:
				ml, mr, sp := m.buildStickerPickerModal(modalStyles)
				if ml != nil {
					root.AddLayers(ml)
					modalRect = mr
					viewerPlacements = sp
				}
			default:
				if ml, mr := m.renderModalLayer(modalStyles); ml != nil {
					root.AddLayers(ml)
					modalRect = mr
				}
			}
		}
		if m.toast != "" {
			tl, tr := m.renderToastLayer(modalStyles)
			root.AddLayers(tl)
			toastRect = tr
		}
		content = lipgloss.NewCompositor(root).Render()
	}

	m.pendingGfxSeq = ""
	if m.imageProtocol != ProtoHalfblocks || len(m.activeKittyIDs) > 0 || m.gfxOut != nil {
		var clipped []inlinePlacement
		if len(placements) > 0 {
			clipped = append(clipped, clipInlinePlacementsWithOverlay(placements, histRect, modalRect, toastRect)...)
		}
		if len(viewerPlacements) > 0 {
			clipped = append(clipped, clipInlinePlacementsWithOverlay(viewerPlacements, modalRect.Inset(1), toastRect)...)
		}
		m.lastPlacements = clipped
		if m.gfxOut != nil {
			m.gfxOut.SetDesired(clipped)
		} else if len(clipped) > 0 || len(m.activeKittyIDs) > 0 {
			gfxSeq, nextIDs := formatGraphicsOverlay(clipped, m.activeKittyIDs)
			m.activeKittyIDs = nextIDs
			m.pendingGfxSeq = gfxSeq
		}
	}
	v.SetContent(content)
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
	if m.chatUnreadOnly && strings.TrimSpace(m.chatFilter) != "" {
		title = fmt.Sprintf("Chats [Unread] (%s)", m.chatFilter)
	} else if m.chatUnreadOnly {
		title = "Chats [Unread]"
	} else if strings.TrimSpace(m.chatFilter) != "" {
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

	const rowH = 4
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
		isFocused := i == m.chatFocusIdx
		isActive := c.ID == m.activeChatID

		avatarW := min(6, w)
		var avatarRows []string
		if avatarW == 6 && m.avatarCache != nil {
			if ae := m.avatarCache[c.ID]; ae != nil && ae.status == thumbReady && len(ae.listRows) == 3 {
				avatarRows = ae.listRows
			}
		}
		if len(avatarRows) == 0 {
			avatarRows = renderChatAvatarLines(c.ID, c.Title, avatarW, 3, styles)
		}
		gapW := 0
		if w > avatarW {
			gapW = 1
		}
		textW := max(0, w-avatarW-gapW)

		tStyle := styles.Emphasis
		pStyle := styles.Panel
		mStyle := styles.Muted
		bgStyle := styles.Panel
		if isActive {
			tStyle = styles.Accent
		}
		if isFocused {
			bgStyle = styles.Selected
			pStyle = styles.Selected
			mStyle = styles.SelectedMuted
			if isActive {
				tStyle = styles.SelectedAccent
			} else {
				tStyle = styles.SelectedEmphasis
			}
		}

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

		ts := formatChatTimestamp(c.LastMessageAt)
		badge := ""
		if c.UnreadCount > 0 {
			badge = fmt.Sprintf("(%d)", c.UnreadCount)
		}
		bStyle := styles.Accent
		if isFocused {
			bStyle = styles.SelectedAccent
		}

		rowTexts := [2]string{c.Title, prev}
		rowStyles := [2]lipgloss.Style{tStyle, pStyle}

		for r := 0; r < 3 && len(lines) < h; r++ {
			var row strings.Builder
			if r < len(avatarRows) {
				row.WriteString(avatarRows[r])
			}
			if gapW > 0 {
				row.WriteString(bgStyle.Render(" "))
			}
			if textW > 0 {
				if r < 2 {
					row.WriteString(renderLine(rowStyles[r], rowTexts[r], textW))
				} else {
					badgeW := displayWidth(badge)
					tsStr := ansi.Truncate(ts, max(0, textW-badgeW-1), "…")
					if badge == "" {
						tsStr = ansi.Truncate(ts, textW, "…")
					}
					tsW := displayWidth(tsStr)
					gap := max(0, textW-tsW-badgeW)
					if tsStr != "" {
						row.WriteString(mStyle.Render(tsStr))
					}
					if gap > 0 {
						row.WriteString(bgStyle.Render(strings.Repeat(" ", gap)))
					}
					if badge != "" {
						row.WriteString(bStyle.Render(badge))
					}
				}
			}
			lines = append(lines, row.String())
		}
		if len(lines) < h {
			lines = append(lines, "")
		}
	}

	return framePane(title, "", m.focus == FocusChats, rect.Dx(), rect.Dy(), lines, styles)
}

var chatAvatarPalette = [][2]rgb{
	{{42, 122, 142}, {22, 63, 75}},
	{{159, 83, 103}, {76, 38, 49}},
	{{87, 137, 79}, {39, 66, 36}},
	{{154, 113, 54}, {72, 51, 23}},
}

func chatAvatarInitials(name string) string {
	fields := strings.Fields(name)
	if len(fields) == 0 {
		return "?"
	}
	initials := make([]rune, 0, 2)
	for _, field := range fields {
		for _, v := range field {
			initials = append(initials, unicode.ToUpper(v))
			break
		}
		if len(initials) == 2 {
			break
		}
	}
	return string(initials)
}

func renderChatAvatarLines(seed, name string, w, h int, styles renderStyles) []string {
	if w <= 0 || h <= 0 {
		return nil
	}
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(seed))
	_, _ = hash.Write([]byte{0})
	_, _ = hash.Write([]byte(name))
	colors := chatAvatarPalette[int(hash.Sum32())%len(chatAvatarPalette)]

	fillSt := lipgloss.NewStyle().Foreground(rgba(colors[0])).Background(rgba(colors[1]))
	initSt := lipgloss.NewStyle().Foreground(rgba(textColor)).Background(rgba(colors[1])).Bold(true)
	if styles.Dim {
		fillSt = fillSt.Faint(true)
		initSt = initSt.Faint(true)
	}

	initials := ansi.Truncate(chatAvatarInitials(name), w, "")
	initW := displayWidth(initials)
	initX := centeredX(w, initW)
	initY := h / 2

	fillRow := fillSt.Render(strings.Repeat("░", w))
	rows := make([]string, h)
	for r := 0; r < h; r++ {
		if r != initY || initials == "" {
			rows[r] = fillRow
			continue
		}
		leftW := initX
		rightW := max(0, w-leftW-initW)
		var b strings.Builder
		if leftW > 0 {
			b.WriteString(fillSt.Render(strings.Repeat("░", leftW)))
		}
		b.WriteString(initSt.Render(initials))
		if rightW > 0 {
			b.WriteString(fillSt.Render(strings.Repeat("░", rightW)))
		}
		rows[r] = b.String()
	}
	return rows
}

func (m *AppModel) renderConversationPane(rect image.Rectangle, styles renderStyles) (string, []inlinePlacement, image.Rectangle) {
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
		return framePane(title, rightBadge, focused, rect.Dx(), rect.Dy(), nil, styles), nil, image.Rectangle{}
	}

	w := inner.Dx()
	h := inner.Dy()

	if m.activeChatID == "" {
		lines := make([]string, h)
		msg := "Select a chat to start messaging"
		mw := min(w, displayWidth(msg))
		lines[h/2] = strings.Repeat(" ", centeredX(w, mw)) + renderLine(styles.Muted, msg, mw)
		return framePane(title, rightBadge, focused, rect.Dx(), rect.Dy(), lines, styles), nil, image.Rectangle{}
	}

	compH := 3
	if m.replyTarget != nil && m.replyTarget.ChatID == m.activeChatID {
		compH = 4
	}
	compH = min(compH, max(1, h-2))
	histH := max(0, h-compH)

	lines := make([]string, 0, h)
	var placements []inlinePlacement
	var histRect image.Rectangle
	var availH int

	// History area
	if histH > 0 {
		errLines := 0
		if errStr := m.historyErr[m.activeChatID]; errStr != "" {
			lines = append(lines, renderLine(styles.Error, errStr, w))
			errLines = 1
		}
		availH = max(0, histH-errLines)
		histRect = image.Rect(inner.Min.X, inner.Min.Y+errLines, inner.Max.X, inner.Min.Y+errLines+availH)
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
			histLines, histPlacements := m.renderVisibleMessages(m.activeChatID, msgs, w, availH, histRect.Min, styles)
			placements = histPlacements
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

	var statusParts []string
	if m.activeChatID != "" {
		msgs := m.messages[m.activeChatID]
		if m.historyLoading[m.activeChatID] {
			if len(msgs) > 0 {
				statusParts = append(statusParts, "Loading older…")
			} else {
				statusParts = append(statusParts, "Loading…")
			}
		}
		if len(msgs) > 0 && availH > 0 {
			if ready, loading, total := m.visibleThumbProgress(m.activeChatID, msgs, w, availH); loading > 0 {
				statusParts = append(statusParts, fmt.Sprintf("Photos %d/%d…", ready, total))
			}
		}
		if !m.detailsOpen && rect.Dx() >= 4 {
			statusParts = append(statusParts, "ⓘ")
		}
	}
	rightBadge = strings.Join(statusParts, " ")

	return framePane(title, rightBadge, focused, rect.Dx(), rect.Dy(), lines, styles), placements, histRect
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

func isVisualMedia(msg backend.Message) bool {
	return msg.Kind == "image" || (msg.Kind == "sticker" && msg.StickerID != "")
}

func (m *AppModel) messageHeight(chatID string, msgs []backend.Message, idx int, bodyW int) int {
	msg := msgs[idx]
	h := 2 // reserved top + bottom border rows (telegram-tui style, no layout jump)
	if idx == 0 || msgs[idx-1].SenderMID != msg.SenderMID {
		h++
	}
	if msg.ReplyToID != "" {
		if findReplyTarget(msgs, msg.ReplyToID) != nil {
			h += 2
		} else {
			h++
		}
	}
	if isVisualMedia(msg) {
		h += singleThumbH
		if msg.Text != "" && msg.Text != "[Photo]" && msg.Text != "[Sticker]" {
			h += len(m.wrapMessageBody(chatID, msg, bodyW))
		}
	} else {
		h += len(m.wrapMessageBody(chatID, msg, bodyW))
	}
	if len(msg.Reactions) > 0 {
		h++
	}
	return h
}

type msgBlock struct {
	start int // inclusive index in msgs
	end   int // exclusive index in msgs
}

const imageGroupWindow = 60 * time.Second

func canGroupImages(a, b backend.Message) bool {
	if a.Kind != "image" || b.Kind != "image" {
		return false
	}
	if a.SenderMID != b.SenderMID {
		return false
	}
	if a.ReplyToID != "" || b.ReplyToID != "" {
		return false
	}
	diff := b.SentAt.Sub(a.SentAt)
	if diff < 0 {
		diff = -diff
	}
	return diff <= imageGroupWindow
}

func groupMessageBlocks(msgs []backend.Message) []msgBlock {
	if len(msgs) == 0 {
		return nil
	}
	blocks := make([]msgBlock, 0, len(msgs))
	i := 0
	for i < len(msgs) {
		j := i + 1
		for j < len(msgs) && canGroupImages(msgs[j-1], msgs[j]) {
			j++
		}
		blocks = append(blocks, msgBlock{start: i, end: j})
		i = j
	}
	return blocks
}

func (m *AppModel) blockHeight(chatID string, msgs []backend.Message, blk msgBlock, bodyW int) int {
	if blk.end-blk.start == 1 {
		return m.messageHeight(chatID, msgs, blk.start, bodyW)
	}
	h := 0
	first := msgs[blk.start]
	if blk.start == 0 || msgs[blk.start-1].SenderMID != first.SenderMID {
		h++
	}
	perRow := max(1, bodyW/albumCellOuterW)
	n := blk.end - blk.start
	numRows := (n + perRow - 1) / perRow
	h += numRows * (albumCellThumbH + 2)
	return h
}

func (m *AppModel) visibleImageIndices(chatID string, msgs []backend.Message, w, h int) []int {
	if h <= 0 || w <= 0 || len(msgs) == 0 {
		return nil
	}
	bodyW := max(1, w-4)
	if w >= 10 {
		bodyW = max(1, w-8)
	} else if w < 4 {
		bodyW = w
	}
	blocks := groupMessageBlocks(msgs)
	targetEnd := m.msgScroll + h
	acc := 0
	var indices []int
	for bi := len(blocks) - 1; bi >= 0; bi-- {
		blk := blocks[bi]
		bh := m.blockHeight(chatID, msgs, blk, bodyW)
		msgBottom := acc
		msgTop := acc + bh
		acc = msgTop
		if msgTop <= m.msgScroll {
			continue
		}
		if msgBottom >= targetEnd {
			break
		}
		if blk.end-blk.start == 1 {
			if isVisualMedia(msgs[blk.start]) {
				indices = append(indices, blk.start)
			}
		} else {
			perRow := max(1, bodyW/albumCellOuterW)
			n := blk.end - blk.start
			numRows := (n + perRow - 1) / perRow
			rowH := albumCellThumbH + 2
			for r := numRows - 1; r >= 0; r-- {
				rowBottom := msgBottom + (numRows-1-r)*rowH
				rowTop := rowBottom + rowH
				if rowTop <= m.msgScroll {
					continue
				}
				if rowBottom >= targetEnd {
					break
				}
				rowStart := blk.start + r*perRow
				rowEnd := min(blk.end, rowStart+perRow)
				for idx := rowStart; idx < rowEnd; idx++ {
					if msgs[idx].Kind == "image" {
						indices = append(indices, idx)
					}
				}
			}
		}
		if msgTop >= targetEnd {
			break
		}
	}
	return indices
}

func (m *AppModel) visibleThumbProgress(chatID string, msgs []backend.Message, w, h int) (ready, loading, total int) {
	indices := m.visibleImageIndices(chatID, msgs, w, h)
	total = len(indices)
	for _, idx := range indices {
		e := m.getThumbEntry(chatID, msgs[idx].ID)
		if e == nil || e.status == thumbMissing || e.status == thumbLoading {
			loading++
		} else if e.status == thumbReady {
			ready++
		}
	}
	return ready, loading, total
}

func findReplyTarget(msgs []backend.Message, replyToID string) *backend.Message {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].ID == replyToID {
			return &msgs[i]
		}
	}
	return nil
}

func formatSenderHeader(msg backend.Message, styles renderStyles) string {
	senderName := msg.SenderName
	if senderName == "" {
		senderName = msg.SenderMID
	}
	ts := msg.SentAt.Local().Format("15:04")
	return styles.senderStyle(msg.SenderAccentID).Render(senderName) + styles.Muted.Render("  "+ts)
}

func (m *AppModel) messageSenderAvatar(senderMID, senderName string, styles renderStyles) []string {
	if m.avatarCache != nil && senderMID != "" {
		if ae := m.avatarCache[senderMID]; ae != nil && ae.status == thumbReady && len(ae.msgRows) == 2 {
			return ae.msgRows
		}
	}
	return renderChatAvatarLines(senderMID, senderName, 4, 2, styles)
}

func (m *AppModel) renderSingleMessage(
	chatID string,
	msgs []backend.Message,
	idx int,
	w, bodyW int,
	selected bool,
	styles renderStyles,
) ([]string, []inlinePlacement) {
	msg := msgs[idx]
	showHeader := idx == 0 || msgs[idx-1].SenderMID != msg.SenderMID

	avatarColW := 0
	if w >= 10 {
		avatarColW = 4
	}
	frameW := max(1, w-avatarColW)
	innerW := max(1, frameW-2)
	cardBodyW := bodyW
	if avatarColW > 0 {
		cardBodyW = max(1, frameW-4)
	}

	var bodyLines []string
	if !isVisualMedia(msg) || (msg.Text != "" && msg.Text != "[Photo]" && msg.Text != "[Sticker]") {
		bodyLines = m.wrapMessageBody(chatID, msg, cardBodyW)
	}

	out := make([]string, 0, 4+len(bodyLines)+singleThumbH)
	var placements []inlinePlacement

	var avatarRows []string
	if avatarColW == 4 && showHeader {
		senderName := msg.SenderName
		if senderName == "" {
			senderName = msg.SenderMID
		}
		avatarRows = m.messageSenderAvatar(msg.SenderMID, senderName, styles)
	}

	leftPrefix := func(rowIdx int) string {
		if avatarColW == 0 {
			return ""
		}
		if rowIdx < len(avatarRows) {
			return avatarRows[rowIdx]
		}
		return strings.Repeat(" ", avatarColW)
	}

	var lBar, rBar string
	if frameW >= 4 {
		if selected {
			lBar = styles.FocusedBorder.Render("│")
			rBar = styles.FocusedBorder.Render("│")
		} else {
			lBar = " "
			rBar = " "
		}
	}

	wrapRow := func(content string) string {
		rowIdx := len(out)
		prefix := leftPrefix(rowIdx)
		if frameW < 4 {
			return prefix + fitLine(content, frameW)
		}
		return prefix + lBar + " " + fitLine(content, cardBodyW) + " " + rBar
	}

	if showHeader {
		headerPrefix := leftPrefix(0)
		if avatarColW > 0 {
			headerPrefix += " "
		}
		out = append(out, headerPrefix+fitLine(formatSenderHeader(msg, styles), max(1, w-avatarColW-1)))
	}

	topRowPrefix := leftPrefix(len(out))
	if selected && frameW >= 4 {
		out = append(out, topRowPrefix+styles.FocusedBorder.Render("╭"+strings.Repeat("─", innerW)+"╮"))
	} else {
		out = append(out, topRowPrefix)
	}

	if msg.ReplyToID != "" {
		if ref := findReplyTarget(msgs, msg.ReplyToID); ref != nil {
			refSender := ref.SenderName
			if refSender == "" {
				refSender = ref.SenderMID
			}
			refText := strings.ReplaceAll(ref.Text, "\n", " ")
			if refText == "" {
				refText = "[" + ref.Kind + "]"
			}
			out = append(out, wrapRow(styles.Muted.Render("Reply · "+refSender)))
			out = append(out, wrapRow(styles.Muted.Render(refText)))
		} else {
			out = append(out, wrapRow(styles.Muted.Render("Reply · #"+msg.ReplyToID)))
		}
	}

	if isVisualMedia(msg) {
		entry := m.getThumbEntry(chatID, msg.ID)
		thumbTopY := len(out)
		thumbX := avatarColW + 2
		if frameW < 4 {
			thumbX = avatarColW
		}
		mediaLabel := "[Photo]"
		if msg.Kind == "sticker" {
			mediaLabel = "[Sticker]"
		}
		switch {
		case entry != nil && entry.status == thumbReady && entry.single.Protocol != ProtoHalfblocks && entry.single.Width > 0 && entry.single.Height > 0:
			placements = append(placements, inlinePlacement{
				Protocol: entry.single.Protocol,
				ImageID:  entry.single.ImageID,
				X:        thumbX,
				Y:        thumbTopY,
				Width:    entry.single.Width,
				Height:   entry.single.Height,
				Text:     entry.single.Transmit,
			})
			for r := 0; r < singleThumbH; r++ {
				out = append(out, wrapRow(""))
			}
		case entry != nil && entry.status == thumbReady && entry.single.Protocol == ProtoHalfblocks && len(entry.single.Rows) > 0:
			for r := 0; r < singleThumbH; r++ {
				rowStr := ""
				if r < len(entry.single.Rows) {
					rowStr = entry.single.Rows[r]
				}
				out = append(out, wrapRow(rowStr))
			}
		case entry != nil && entry.status == thumbLoading:
			out = append(out, wrapRow(styles.Muted.Render(mediaLabel+" Loading…")))
			for r := 1; r < singleThumbH; r++ {
				out = append(out, wrapRow(""))
			}
		case entry != nil && entry.status == thumbFailed:
			out = append(out, wrapRow(styles.Error.Render(mediaLabel+" (failed)")))
			for r := 1; r < singleThumbH; r++ {
				out = append(out, wrapRow(""))
			}
		default:
			out = append(out, wrapRow(styles.Muted.Render(mediaLabel)))
			for r := 1; r < singleThumbH; r++ {
				out = append(out, wrapRow(""))
			}
		}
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

	if selected && frameW >= 4 {
		out = append(out, leftPrefix(len(out))+styles.FocusedBorder.Render("╰"+strings.Repeat("─", innerW)+"╯"))
	} else {
		out = append(out, "")
	}
	return out, placements
}

func (m *AppModel) renderMultiImageBlock(
	chatID string,
	msgs []backend.Message,
	blk msgBlock,
	w, bodyW int,
	styles renderStyles,
) ([]string, []inlinePlacement) {
	first := msgs[blk.start]
	perRow := max(1, bodyW/albumCellOuterW)
	n := blk.end - blk.start
	numRows := (n + perRow - 1) / perRow

	out := make([]string, 0, 1+numRows*(albumCellThumbH+2))
	var placements []inlinePlacement

	leftPad := ""
	leftOffset := 0
	if w >= 10 {
		leftPad = "     "
		leftOffset = 5
	} else if w >= 4 {
		leftPad = "  "
		leftOffset = 2
	}

	if blk.start == 0 || msgs[blk.start-1].SenderMID != first.SenderMID {
		if w >= 10 {
			senderName := first.SenderName
			if senderName == "" {
				senderName = first.SenderMID
			}
			avRows := m.messageSenderAvatar(first.SenderMID, senderName, styles)
			out = append(out, avRows[0]+" "+fitLine(formatSenderHeader(first, styles), max(1, w-5)))
		} else {
			out = append(out, leftPad+fitLine(formatSenderHeader(first, styles), bodyW))
		}
	}

	topRule := strings.Repeat("─", albumCellThumbW)
	blankCell := strings.Repeat(" ", albumCellOuterW)

	for r := 0; r < numRows; r++ {
		rowStart := blk.start + r*perRow
		rowEnd := min(blk.end, rowStart+perRow)
		rowBaseY := len(out)

		var topLine, botLine strings.Builder
		topLine.WriteString(leftPad)
		botLine.WriteString(leftPad)
		for idx := rowStart; idx < rowEnd; idx++ {
			if idx == m.msgFocusIdx {
				topLine.WriteString(styles.FocusedBorder.Render("╭" + topRule + "╮"))
				botLine.WriteString(styles.FocusedBorder.Render("╰" + topRule + "╯"))
			} else {
				topLine.WriteString(blankCell)
				botLine.WriteString(blankCell)
			}
		}
		out = append(out, fitLine(topLine.String(), w))

		for cellRow := 0; cellRow < albumCellThumbH; cellRow++ {
			var mid strings.Builder
			mid.WriteString(leftPad)
			for idx := rowStart; idx < rowEnd; idx++ {
				msg := msgs[idx]
				sel := idx == m.msgFocusIdx
				lBar, rBar := " ", " "
				if sel {
					lBar = styles.FocusedBorder.Render("│")
					rBar = styles.FocusedBorder.Render("│")
				}
				entry := m.getThumbEntry(chatID, msg.ID)
				cellContent := ""
				switch {
				case entry != nil && entry.status == thumbReady && entry.album.Protocol != ProtoHalfblocks && entry.album.Width > 0 && entry.album.Height > 0:
					if cellRow == 0 {
						cellX := leftOffset + (idx-rowStart)*albumCellOuterW + 1
						placements = append(placements, inlinePlacement{
							Protocol: entry.album.Protocol,
							ImageID:  entry.album.ImageID,
							X:        cellX,
							Y:        rowBaseY + 1,
							Width:    entry.album.Width,
							Height:   entry.album.Height,
							Text:     entry.album.Transmit,
						})
					}
				case entry != nil && entry.status == thumbReady && entry.album.Protocol == ProtoHalfblocks && len(entry.album.Rows) > 0:
					if cellRow < len(entry.album.Rows) {
						cellContent = entry.album.Rows[cellRow]
					}
				case entry != nil && entry.status == thumbLoading:
					if cellRow == 0 {
						cellContent = styles.Muted.Render("[Photo] Loading…")
					}
				case entry != nil && entry.status == thumbFailed:
					if cellRow == 0 {
						cellContent = styles.Error.Render("[Photo] (failed)")
					}
				default:
					if cellRow == 0 {
						cellContent = styles.Muted.Render("[Photo]")
					}
				}
				mid.WriteString(lBar)
				mid.WriteString(fitLine(cellContent, albumCellThumbW))
				mid.WriteString(rBar)
			}
			out = append(out, fitLine(mid.String(), w))
		}

		out = append(out, fitLine(botLine.String(), w))
	}

	return out, placements
}

// renderVisibleMessages renders only the messages overlapping the visible viewport,
// walking backwards from the newest message and stopping once the viewport is filled.
func (m *AppModel) renderVisibleMessages(chatID string, msgs []backend.Message, w, h int, histOrigin image.Point, styles renderStyles) ([]string, []inlinePlacement) {
	if h <= 0 || w <= 0 || len(msgs) == 0 {
		return nil, nil
	}
	bodyW := max(1, w-4)
	if w >= 10 {
		bodyW = max(1, w-8)
	} else if w < 4 {
		bodyW = w
	}

	m.msgHistHeight = h
	blocks := groupMessageBlocks(msgs)

	// Ensure focused message (or focused row inside a multi-image album) is visible.
	if m.ensureFocusVisible && m.msgFocusIdx >= 0 && m.msgFocusIdx < len(msgs) {
		below := 0
		focusH := 0
		for bi := len(blocks) - 1; bi >= 0; bi-- {
			blk := blocks[bi]
			bh := m.blockHeight(chatID, msgs, blk, bodyW)
			if m.msgFocusIdx >= blk.start && m.msgFocusIdx < blk.end {
				if blk.end-blk.start == 1 {
					focusH = bh
				} else {
					perRow := max(1, bodyW/albumCellOuterW)
					n := blk.end - blk.start
					numRows := (n + perRow - 1) / perRow
					rowH := albumCellThumbH + 2
					r := (m.msgFocusIdx - blk.start) / perRow
					below += (numRows - 1 - r) * rowH
					focusH = rowH
					if r == 0 && (blk.start == 0 || msgs[blk.start-1].SenderMID != msgs[blk.start].SenderMID) {
						focusH++
					}
				}
				break
			}
			below += bh
		}
		if below < m.msgScroll {
			m.msgScroll = below
		} else if below+focusH > m.msgScroll+h {
			m.msgScroll = below + focusH - min(h, focusH)
		}
		m.ensureFocusVisible = false
	}

	type renderedChunk struct {
		lines      []string
		placements []inlinePlacement
	}

	// Walk backwards from newest block, collecting only blocks that overlap [msgScroll, msgScroll+h).
	targetEnd := m.msgScroll + h
	acc := 0
	var chunks []renderedChunk
	oldestIdx := len(msgs) - 1
	for bi := len(blocks) - 1; bi >= 0; bi-- {
		blk := blocks[bi]
		mh := m.blockHeight(chatID, msgs, blk, bodyW)
		msgBottom := acc
		msgTop := acc + mh
		acc = msgTop
		oldestIdx = blk.start

		if msgTop <= m.msgScroll {
			continue
		}
		if msgBottom >= targetEnd {
			break
		}
		var lines []string
		var pls []inlinePlacement
		if blk.end-blk.start == 1 {
			lines, pls = m.renderSingleMessage(chatID, msgs, blk.start, w, bodyW, blk.start == m.msgFocusIdx, styles)
		} else {
			lines, pls = m.renderMultiImageBlock(chatID, msgs, blk, w, bodyW, styles)
		}
		chunks = append(chunks, renderedChunk{lines: lines, placements: pls})
		if msgTop >= targetEnd {
			break
		}
	}
	m.oldestVisibleMsgIdx = oldestIdx

	// Optional top banner when loading older messages or when the oldest loaded message is in view.
	var banner string
	if m.historyLoading[chatID] {
		banner = renderLine(styles.Muted, "⟳ Loading older messages...", w)
	} else if oldestIdx == 0 && acc < targetEnd && !m.historyExhausted[chatID] && m.historyCursor[chatID] != "" {
		banner = renderLine(styles.Muted, "↑ Scroll up to load older messages", w)
	}

	// Flatten chunks in chronological order.
	totalCollected := 0
	for _, c := range chunks {
		totalCollected += len(c.lines)
	}
	flat := make([]string, 0, totalCollected+1)
	chunkStartFlat := make([]int, len(chunks))
	if banner != "" {
		flat = append(flat, banner)
	}
	for i := len(chunks) - 1; i >= 0; i-- {
		chunkStartFlat[i] = len(flat)
		flat = append(flat, chunks[i].lines...)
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

	skippedBelow := 0
	if len(chunks) > 0 {
		noBanner := totalCollected
		skippedBelow = max(0, acc-noBanner)
	}

	localScroll := max(0, m.msgScroll-skippedBelow)
	end := max(0, len(flat)-localScroll)
	start := max(0, end-h)
	visible := flat[start:end]
	padTop := max(0, h-len(visible))

	var allPlacements []inlinePlacement
	for i := len(chunks) - 1; i >= 0; i-- {
		for _, p := range chunks[i].placements {
			flatY := chunkStartFlat[i] + p.Y
			p.X += histOrigin.X
			p.Y = histOrigin.Y + padTop + (flatY - start)
			allPlacements = append(allPlacements, p)
		}
	}

	return visible, allPlacements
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

	stickerBtn := "[Sticker]"
	fileBtn := "[File]"
	sendBtn := "[Send]"
	btnsW := displayWidth(stickerBtn) + 1 + displayWidth(fileBtn) + 1 + displayWidth(sendBtn)
	inputW := max(8, w-btnsW-1)

	m.composer.SetWidth(inputW)
	m.composer.SetHeight(remH)
	compRows := strings.Split(m.composer.View(), "\n")
	btns := styles.Accent.Render(stickerBtn) + " " + styles.Accent.Render(fileBtn) + " " + styles.Accent.Render(sendBtn)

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
	if avW == 10 && avH == 4 && m.avatarCache != nil {
		if ae := m.avatarCache[ac.ID]; ae != nil && ae.status == thumbReady && len(ae.detailsRows) == avH {
			for _, row := range ae.detailsRows {
				if len(lines) >= h {
					break
				}
				lines = append(lines, avPad+row)
			}
			goto afterAvatar
		}
	}
	{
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
	}
afterAvatar:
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

	if d := m.details[ac.ID]; d != nil && (len(d.Members) > 0 || len(d.Invitees) > 0) && len(lines) < h {
		var listLines []string
		if len(d.Members) > 0 {
			listLines = append(listLines, renderLine(styles.Accent, fmt.Sprintf("Members (%d)", len(d.Members)), w))
			for _, mem := range d.Members {
				label := "  " + mem.Name
				if mem.IsCurrent {
					label += " (you)"
				}
				listLines = append(listLines, renderLine(styles.Base, label, w))
			}
		}
		if len(d.Invitees) > 0 {
			if len(listLines) > 0 {
				listLines = append(listLines, "")
			}
			listLines = append(listLines, renderLine(styles.Accent, fmt.Sprintf("Invitees (%d)", len(d.Invitees)), w))
			for _, inv := range d.Invitees {
				listLines = append(listLines, renderLine(styles.Muted, "  "+inv.Name, w))
			}
		}
		avail := max(0, h-len(lines))
		maxScroll := max(0, len(listLines)-avail)
		if m.detailsScroll > maxScroll {
			m.detailsScroll = maxScroll
		}
		start := min(m.detailsScroll, len(listLines))
		end := min(len(listLines), start+avail)
		lines = append(lines, listLines[start:end]...)
	} else if m.detailsLoading && len(lines) < h {
		lines = append(lines, renderLine(styles.Muted, "Loading details...", w))
	}

	return framePane("Info", rightBadge, m.focus == FocusDetails, rect.Dx(), rect.Dy(), lines, styles)
}

func (m *AppModel) renderModalLayer(styles renderStyles) (*lipgloss.Layer, image.Rectangle) {
	switch m.modal {
	case ModalAuth:
		return m.buildAuthModal(styles)
	case ModalMessageActions:
		actions := messageActionItems(m.selectedMessage())
		items := make([]string, len(actions))
		for i, a := range actions {
			items[i] = a.label
		}
		return m.buildListModal("Message Actions", items, styles)
	case ModalReactionPicker:
		var items []string
		for _, rt := range []int{2, 3, 4, 5, 6, 7} {
			items = append(items, fmt.Sprintf("%s  %s", line.PredefinedReactionEmoji[rt], line.PredefinedReactionName[rt]))
		}
		items = append(items, "x  Remove reaction")
		return m.buildListModal("React", items, styles)
	case ModalChatActions:
		items := []string{
			"o  Open chat",
			"K  Chat info",
			"r  Mark as read",
		}
		return m.buildListModal("Chat Actions", items, styles)
	case ModalContacts:
		contacts := m.filteredContacts()
		var items []string
		if !m.contactsLoaded {
			items = []string{"Loading contacts..."}
		} else if len(contacts) == 0 {
			items = []string{"No matching contacts"}
		} else {
			for _, c := range contacts {
				items = append(items, c.Name)
			}
		}
		return m.buildSearchListModal("Contacts / New Chat", m.searchInput.View(), "↑/↓ select • Enter open chat • Esc close", items, styles)
	case ModalInvites:
		var items []string
		if !m.invitesLoaded {
			items = []string{"Loading invitations..."}
		} else if len(m.invites) == 0 {
			items = []string{"No pending group invitations"}
		} else {
			for _, inv := range m.invites {
				items = append(items, fmt.Sprintf("%s  (%s)", inv.Title, inv.ChatID))
			}
		}
		return m.buildListModal("Group Invitations (a accept • x reject)", items, styles)
	case ModalMsgSearch:
		matches := m.filteredMsgMatches()
		var items []string
		if len(matches) == 0 {
			items = []string{"No matching messages"}
		} else {
			for _, mt := range matches {
				ts := mt.Msg.SentAt.Local().Format("01/02 15:04")
				preview := strings.ReplaceAll(mt.Msg.Text, "\n", " ")
				items = append(items, fmt.Sprintf("[%s] %s: %s", ts, mt.Msg.SenderName, preview))
			}
		}
		return m.buildSearchListModal("Search Messages", m.searchInput.View(), "↑/↓ select • Enter jump • Esc close", items, styles)
	case ModalUserProfile:
		return m.buildUserProfileModal(styles)
	case ModalFileSend:
		return m.buildInputModal("Send File (max 20 MiB)", m.fileInput.View(), "Enter to send • Esc to cancel", styles)
	case ModalChatSearch:
		return m.buildInputModal("Search Chats", m.searchInput.View(), "Type to filter • Enter to apply • Esc to close", styles)
	}
	return nil, image.Rectangle{}
}

func (m *AppModel) buildAuthModal(styles renderStyles) (*lipgloss.Layer, image.Rectangle) {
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
	x := max(0, (m.width-bw)/2)
	y := max(0, (m.height-bh)/2)
	return lipgloss.NewLayer(box).X(x).Y(y).Z(1), image.Rect(x, y, x+bw, y+bh)
}

func (m *AppModel) buildImageViewerModal(styles renderStyles) (*lipgloss.Layer, image.Rectangle, []inlinePlacement) {
	if m.width < 12 || m.height < 8 {
		return nil, image.Rectangle{}, nil
	}
	w := min(m.width-4, max(36, m.width*85/100))
	h := min(m.height-4, max(16, m.height*85/100))
	x := max(0, (m.width-w)/2)
	y := max(0, (m.height-h)/2)
	innerW := max(1, w-2)
	innerH := max(1, h-2)
	imgAreaH := max(1, innerH-2)

	indices := m.conversationImageIndices(m.viewerChatID)
	pos := 0
	msgs := m.messages[m.viewerChatID]
	for i, idx := range indices {
		if msgs[idx].ID == m.viewerMsgID {
			pos = i + 1
			break
		}
	}
	title := "Image"
	if len(indices) > 0 && pos > 0 {
		title = fmt.Sprintf("Image [%d/%d]", pos, len(indices))
	}
	entry := m.getThumbEntry(m.viewerChatID, m.viewerMsgID)
	if entry != nil && entry.srcW > 0 && entry.srcH > 0 {
		title += fmt.Sprintf(" %dx%d", entry.srcW, entry.srcH)
	}

	lines := make([]string, innerH)
	var placements []inlinePlacement
	hint := "←/h prev • →/l next • v download • Esc/q close"
	hintW := min(innerW, displayWidth(hint))
	lines[innerH-1] = strings.Repeat(" ", centeredX(innerW, hintW)) + renderLine(styles.Muted, hint, hintW)

	switch {
	case entry != nil && entry.viewerStatus == thumbReady && entry.viewerProto == m.imageProtocol &&
		entry.viewer.Protocol != ProtoHalfblocks && entry.viewer.Width > 0 && entry.viewer.Height > 0:
		imgX := x + 1 + max(0, (innerW-entry.viewer.Width)/2)
		imgY := y + 1 + max(0, (imgAreaH-entry.viewer.Height)/2)
		placements = append(placements, inlinePlacement{
			Protocol: entry.viewer.Protocol,
			ImageID:  entry.viewer.ImageID,
			X:        imgX,
			Y:        imgY,
			Width:    entry.viewer.Width,
			Height:   entry.viewer.Height,
			Text:     entry.viewer.Transmit,
		})
	case entry != nil && entry.viewerStatus == thumbReady && entry.viewerProto == m.imageProtocol &&
		entry.viewer.Protocol == ProtoHalfblocks && len(entry.viewer.Rows) > 0:
		topPad := max(0, (imgAreaH-len(entry.viewer.Rows))/2)
		leftPad := strings.Repeat(" ", max(0, (innerW-entry.viewer.Width)/2))
		for r, row := range entry.viewer.Rows {
			if topPad+r < imgAreaH {
				lines[topPad+r] = leftPad + row
			}
		}
	case entry != nil && entry.viewerStatus == thumbFailed:
		msg := "Failed to load image"
		mw := min(innerW, displayWidth(msg))
		lines[imgAreaH/2] = strings.Repeat(" ", centeredX(innerW, mw)) + renderLine(styles.Error, msg, mw)
	default:
		msg := "Loading image..."
		mw := min(innerW, displayWidth(msg))
		lines[imgAreaH/2] = strings.Repeat(" ", centeredX(innerW, mw)) + renderLine(styles.Muted, msg, mw)
	}

	box := framePane(title, m.imageProtocol.String(), true, w, h, lines, styles)
	rect := image.Rect(x, y, x+w, y+h)
	return lipgloss.NewLayer(box).X(x).Y(y).Z(1), rect, placements
}

const (
	stickerTileWidth  = 14
	stickerTileHeight = 7
)

func stickerGridGeometry(width, height int) (modalW, modalH, columns, rows int) {
	modalW = min(76, max(32, width-6))
	modalH = min(24, max(12, height-4))
	columns = max(1, (modalW-2)/stickerTileWidth)
	rows = max(1, (modalH-4)/stickerTileHeight)
	return modalW, modalH, columns, rows
}

func (m *AppModel) buildStickerPickerModal(styles renderStyles) (*lipgloss.Layer, image.Rectangle, []inlinePlacement) {
	if m.width < 12 || m.height < 8 {
		return nil, image.Rectangle{}, nil
	}
	modalW, modalH, columns, rows := stickerGridGeometry(m.width, m.height)
	x := max(0, (m.width-modalW)/2)
	y := max(0, (m.height-modalH)/2)
	innerW := max(1, modalW-2)
	innerH := max(1, modalH-2)
	gridH := max(0, innerH-1)

	stickers := m.availableStickers()
	lines := make([]string, innerH)
	var placements []inlinePlacement

	if len(stickers) == 0 {
		msg := "No stickers available"
		mw := min(innerW, displayWidth(msg))
		lines[gridH/2] = strings.Repeat(" ", centeredX(innerW, mw)) + renderLine(styles.Muted, msg, mw)
	} else {
		m.keepStickerSelectionVisible(len(stickers), columns, rows)
		first := m.stickerPickerFirstRow * columns
		gridW := columns * stickerTileWidth
		rightPadW := max(0, innerW-gridW)
		rightPad := ""
		if rightPadW > 0 {
			rightPad = styles.Base.Render(strings.Repeat(" ", rightPadW))
		}

		for r := 0; r < rows; r++ {
			baseLine := r * stickerTileHeight
			if baseLine >= gridH {
				break
			}
			tileH := min(stickerTileHeight, gridH-baseLine)
			rowBuilders := make([]strings.Builder, tileH)

			for c := 0; c < columns; c++ {
				idx := first + r*columns + c
				tileW := min(stickerTileWidth, innerW-c*stickerTileWidth)
				if tileW <= 0 {
					continue
				}
				if idx >= len(stickers) {
					blank := styles.Base.Render(strings.Repeat(" ", tileW))
					for tr := 0; tr < tileH; tr++ {
						rowBuilders[tr].WriteString(blank)
					}
					continue
				}

				stk := stickers[idx]
				st := styles.Base
				if idx == m.modalIdx {
					st = styles.Selected
				}
				var entry *stickerThumbEntry
				if m.stickerThumbCache != nil {
					entry = m.stickerThumbCache[stickerCacheKey(stk.PackageID, stk.StickerID)]
				}

				switch {
				case entry != nil && entry.status == thumbReady && entry.proto == m.imageProtocol &&
					entry.block.Protocol != ProtoHalfblocks && entry.block.Width > 0 && entry.block.Height > 0:
					imgX := x + 1 + c*stickerTileWidth + max(0, (tileW-entry.block.Width)/2)
					imgY := y + 1 + baseLine + max(0, (tileH-entry.block.Height)/2)
					placements = append(placements, inlinePlacement{
						Protocol: entry.block.Protocol,
						ImageID:  entry.block.ImageID,
						X:        imgX,
						Y:        imgY,
						Width:    entry.block.Width,
						Height:   entry.block.Height,
						Text:     entry.block.Transmit,
					})
					blank := st.Render(strings.Repeat(" ", tileW))
					for tr := 0; tr < tileH; tr++ {
						rowBuilders[tr].WriteString(blank)
					}
				case entry != nil && entry.status == thumbReady && entry.proto == m.imageProtocol &&
					entry.block.Protocol == ProtoHalfblocks && len(entry.block.Rows) > 0:
					topPad := max(0, (tileH-len(entry.block.Rows))/2)
					leftPad := max(0, (tileW-entry.block.Width)/2)
					rightTilePad := max(0, tileW-leftPad-entry.block.Width)
					blank := st.Render(strings.Repeat(" ", tileW))
					for tr := 0; tr < tileH; tr++ {
						rowIdx := tr - topPad
						if rowIdx >= 0 && rowIdx < len(entry.block.Rows) {
							if leftPad > 0 {
								rowBuilders[tr].WriteString(st.Render(strings.Repeat(" ", leftPad)))
							}
							rowBuilders[tr].WriteString(entry.block.Rows[rowIdx])
							if rightTilePad > 0 {
								rowBuilders[tr].WriteString(st.Render(strings.Repeat(" ", rightTilePad)))
							}
						} else {
							rowBuilders[tr].WriteString(blank)
						}
					}
				default:
					fallback := "[Sticker]"
					if entry != nil && entry.status == thumbLoading {
						fallback = "Loading…"
					}
					fallback = ansi.Truncate(fallback, tileW, "")
					fw := displayWidth(fallback)
					leftPad := max(0, (tileW-fw)/2)
					rightTilePad := max(0, tileW-leftPad-fw)
					blank := st.Render(strings.Repeat(" ", tileW))
					mid := tileH / 2
					for tr := 0; tr < tileH; tr++ {
						if tr == mid {
							rowBuilders[tr].WriteString(st.Render(strings.Repeat(" ", leftPad) + fallback + strings.Repeat(" ", rightTilePad)))
						} else {
							rowBuilders[tr].WriteString(blank)
						}
					}
				}
			}

			for tr := 0; tr < tileH; tr++ {
				if rightPad != "" {
					rowBuilders[tr].WriteString(rightPad)
				}
				lines[baseLine+tr] = rowBuilders[tr].String()
			}
		}

		footer := "←/→/↑/↓ select • Enter send • Esc/q close"
		if m.modalIdx >= 0 && m.modalIdx < len(stickers) {
			footer = stickers[m.modalIdx].Label + "  •  " + footer
		}
		lines[innerH-1] = renderLine(styles.Muted, footer, innerW)
	}

	box := framePane("Stickers (s / Ctrl+S)", "×", true, modalW, modalH, lines, styles)
	rect := image.Rect(x, y, x+modalW, y+modalH)
	return lipgloss.NewLayer(box).X(x).Y(y).Z(1), rect, placements
}

func (m *AppModel) buildListModal(title string, items []string, styles renderStyles) (*lipgloss.Layer, image.Rectangle) {
	maxW := displayWidth(title) + 4
	for _, it := range items {
		maxW = max(maxW, displayWidth(it)+4)
	}
	w := min(m.width-4, max(32, maxW))
	h := min(m.height-4, len(items)+4)
	innerW := max(1, w-2)
	capRows := max(1, h-2)

	start := 0
	if m.modalIdx >= capRows {
		start = m.modalIdx - capRows + 1
	}
	lines := make([]string, 0, capRows)
	for i := start; i < len(items) && len(lines) < capRows; i++ {
		st := styles.Base
		if i == m.modalIdx {
			st = styles.Selected
		}
		lines = append(lines, renderLine(st, " "+items[i], innerW))
	}
	box := framePane(title, "", true, w, h, lines, styles)
	x := max(0, (m.width-w)/2)
	y := max(0, (m.height-h)/2)
	return lipgloss.NewLayer(box).X(x).Y(y).Z(1), image.Rect(x, y, x+w, y+h)
}

func (m *AppModel) buildSearchListModal(title, inputView, hint string, items []string, styles renderStyles) (*lipgloss.Layer, image.Rectangle) {
	w := min(m.width-4, max(48, m.width/2))
	maxItems := min(12, max(3, len(items)))
	h := min(m.height-4, maxItems+6)
	innerW := max(1, w-2)
	capRows := max(1, h-5)

	lines := make([]string, 0, h-2)
	lines = append(lines, inputView)
	lines = append(lines, styles.Border.Render(strings.Repeat("─", innerW)))

	start := 0
	if m.modalIdx >= capRows {
		start = m.modalIdx - capRows + 1
	}
	for i := start; i < len(items) && len(lines) < 2+capRows; i++ {
		st := styles.Base
		if i == m.modalIdx {
			st = styles.Selected
		}
		lines = append(lines, renderLine(st, " "+items[i], innerW))
	}
	for len(lines) < 2+capRows {
		lines = append(lines, "")
	}
	lines = append(lines, renderLine(styles.Muted, hint, innerW))

	box := framePane(title, "", true, w, h, lines, styles)
	x := max(0, (m.width-w)/2)
	y := max(0, (m.height-h)/2)
	return lipgloss.NewLayer(box).X(x).Y(y).Z(1), image.Rect(x, y, x+w, y+h)
}

func (m *AppModel) buildInputModal(title, inputView, hint string, styles renderStyles) (*lipgloss.Layer, image.Rectangle) {
	w := min(m.width-4, 56)
	h := 6
	innerW := max(1, w-2)
	lines := []string{
		inputView,
		"",
		renderLine(styles.Muted, hint, innerW),
	}
	box := framePane(title, "", true, w, h, lines, styles)
	x := max(0, (m.width-w)/2)
	y := max(0, (m.height-h)/2)
	return lipgloss.NewLayer(box).X(x).Y(y).Z(1), image.Rect(x, y, x+w, y+h)
}

func (m *AppModel) buildUserProfileModal(styles renderStyles) (*lipgloss.Layer, image.Rectangle) {
	w := min(m.width-4, 54)
	innerW := max(1, w-2)
	var lines []string
	if m.userProfileLoading || m.userProfile == nil {
		lines = []string{"", renderLine(styles.Muted, "Loading profile...", innerW), ""}
	} else {
		p := m.userProfile
		avPad := strings.Repeat(" ", centeredX(innerW, 10))
		if len(m.userProfileAvatar) == 4 {
			for _, r := range m.userProfileAvatar {
				lines = append(lines, avPad+r)
			}
		} else {
			for _, r := range renderChatAvatarLines(p.MID, p.DisplayName, 10, 4, styles) {
				lines = append(lines, avPad+r)
			}
		}
		lines = append(lines, "")
		lines = append(lines, renderLine(styles.Emphasis, " "+p.DisplayName, innerW))
		if p.OriginalName != "" {
			lines = append(lines, renderLine(styles.Muted, " Name: "+p.OriginalName, innerW))
		}
		if p.StatusMessage != "" {
			for _, wl := range wrapText(p.StatusMessage, max(1, innerW-2)) {
				lines = append(lines, renderLine(styles.Base, " "+wl, innerW))
			}
		}
		lines = append(lines, renderLine(styles.Muted, " MID: "+p.MID, innerW))
		lines = append(lines, "")
		hint := " Esc/q close"
		if !p.IsSelf {
			hint = " Enter/c open chat • Esc/q close"
		}
		lines = append(lines, renderLine(styles.Accent, hint, innerW))
	}
	h := min(m.height-4, len(lines)+2)
	box := framePane("User Profile", "", true, w, h, lines, styles)
	x := max(0, (m.width-w)/2)
	y := max(0, (m.height-h)/2)
	return lipgloss.NewLayer(box).X(x).Y(y).Z(1), image.Rect(x, y, x+w, y+h)
}

func (m *AppModel) renderToastLayer(styles renderStyles) (*lipgloss.Layer, image.Rectangle) {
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
	bh := lipgloss.Height(box)
	x := max(0, m.width-bw-2)
	return lipgloss.NewLayer(box).X(x).Y(1).Z(2), image.Rect(x, 1, x+bw, 1+bh)
}
