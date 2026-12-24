package tui

import (
	"context"
	"fmt"
	"image"
	"strings"
	"time"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/kongesque/line-cli/internal/backend"
	"github.com/kongesque/line-cli/pkg/line"
)

type ModalKind uint8

const (
	ModalNone ModalKind = iota
	ModalAuth
	ModalMessageActions
	ModalReactionPicker
	ModalFileSend
	ModalChatSearch
)

// Messages sent into Bubble Tea's Update loop.
type (
	sessionCheckMsg struct {
		ok   bool
		mid  string
		name string
		err  error
	}
	streamMsg struct {
		payload tea.Msg
	}
	authEventMsg struct {
		event backend.AuthEvent
	}
	watchEventMsg struct {
		event backend.WatchEvent
	}
	chatsLoadedMsg struct {
		chats []backend.Chat
		err   error
	}
	historyLoadedMsg struct {
		chatID     string
		msgs       []backend.Message
		nextCursor string
		exhausted  bool
		older      bool
		err        error
	}
	detailsLoadedMsg struct {
		chatID  string
		details *backend.ChatDetails
		err     error
	}
	sendResultMsg struct {
		chatID string
		tempID string
		msg    *backend.Message
		err    error
	}
	actionResultMsg struct {
		label string
		err   error
	}
	downloadResultMsg struct {
		path string
		err  error
	}
	toastExpiredMsg struct {
		gen uint64
	}
)

type cachedWrap struct {
	text      string
	sendState backend.SendState
	lines     []string
}

type chatWrapCache struct {
	width   int
	entries map[string]cachedWrap
}

type AppModel struct {
	svc backend.Service
	ctx context.Context

	width  int
	height int

	focus       Focus
	detailsOpen bool
	connection  backend.ConnectionState

	// Auth state
	auth          backend.AuthEvent
	authModeQR    bool
	authEmailIdx  int // 0 = email, 1 = password
	emailInput    textinput.Model
	passwordInput textinput.Model
	authCancel    context.CancelFunc

	// Chats state
	chats        []backend.Chat
	chatsLoading bool
	chatsLoaded  bool
	chatsErr     string
	chatFilter   string
	chatFocusIdx int
	activeChatID string

	// Messages state (keyed by chatID)
	messages            map[string][]backend.Message
	historyLoading      map[string]bool
	historyErr          map[string]string
	historyCursor       map[string]string
	historyExhausted    map[string]bool
	msgFocusIdx         int
	msgScroll           int
	ensureFocusVisible  bool
	oldestVisibleMsgIdx int
	msgHistHeight       int
	replyTarget         *backend.Message
	msgWrapCache        map[string]*chatWrapCache

	// Composer
	composer textarea.Model

	// Details
	details        map[string]*backend.ChatDetails
	detailsLoading bool

	// Modals
	modal       ModalKind
	modalIdx    int
	fileInput   textinput.Model
	searchInput textinput.Model

	// Toast
	toast      string
	toastIsErr bool
	toastGen   uint64

	// Mouse double-click tracking
	lastClickID string
	lastClickAt time.Time

	// Background stream channel
	streamCh       chan tea.Msg
	watcherStarted bool
	tempSeq        int64
}

func NewAppModel(ctx context.Context, svc backend.Service) *AppModel {
	comp := textarea.New()
	comp.Placeholder = "Message..."
	comp.Prompt = ""
	comp.ShowLineNumbers = false
	comp.SetHeight(2)
	comp.CharLimit = 10000

	emailIn := textinput.New()
	emailIn.Placeholder = "you@example.com"
	emailIn.Prompt = "Email:    "
	emailIn.SetWidth(36)

	passIn := textinput.New()
	passIn.Placeholder = "Password"
	passIn.Prompt = "Password: "
	passIn.EchoMode = textinput.EchoPassword
	passIn.EchoCharacter = '•'
	passIn.SetWidth(36)

	fileIn := textinput.New()
	fileIn.Placeholder = "/path/to/file (max 20 MiB)"
	fileIn.Prompt = "File: "
	fileIn.SetWidth(42)

	searchIn := textinput.New()
	searchIn.Placeholder = "Filter chats..."
	searchIn.Prompt = "/ "
	searchIn.SetWidth(36)

	return &AppModel{
		svc:              svc,
		ctx:              ctx,
		focus:            FocusChats,
		connection:       backend.ConnectionConnecting,
		authModeQR:       true,
		emailInput:       emailIn,
		passwordInput:    passIn,
		messages:         make(map[string][]backend.Message),
		historyLoading:   make(map[string]bool),
		historyErr:       make(map[string]string),
		historyCursor:    make(map[string]string),
		historyExhausted: make(map[string]bool),
		details:          make(map[string]*backend.ChatDetails),
		msgWrapCache:     make(map[string]*chatWrapCache),
		composer:         comp,
		fileInput:        fileIn,
		searchInput:      searchIn,
		msgFocusIdx:      -1,
		streamCh:         make(chan tea.Msg, 64),
	}
}

func (m *AppModel) Init() tea.Cmd {
	return tea.Batch(
		m.checkSessionCmd(),
		waitStreamCmd(m.streamCh),
	)
}

func waitStreamCmd(ch <-chan tea.Msg) tea.Cmd {
	return func() tea.Msg {
		msg, ok := <-ch
		if !ok {
			return nil
		}
		return streamMsg{payload: msg}
	}
}

func (m *AppModel) checkSessionCmd() tea.Cmd {
	return func() tea.Msg {
		ok, mid, name, err := m.svc.HasSession(m.ctx)
		return sessionCheckMsg{ok: ok, mid: mid, name: name, err: err}
	}
}

func (m *AppModel) startQRLoginCmd() tea.Cmd {
	if m.authCancel != nil {
		m.authCancel()
	}
	authCtx, cancel := context.WithCancel(m.ctx)
	m.authCancel = cancel
	ch := m.streamCh
	return func() tea.Msg {
		err := m.svc.StartQRLogin(authCtx, func(ev backend.AuthEvent) {
			select {
			case ch <- authEventMsg{event: ev}:
			default:
			}
		})
		if err != nil && authCtx.Err() == nil {
			ch <- authEventMsg{event: backend.AuthEvent{State: backend.AuthError, Err: err, Message: err.Error()}}
		}
		return nil
	}
}

func (m *AppModel) startEmailLoginCmd(email, password string) tea.Cmd {
	if m.authCancel != nil {
		m.authCancel()
	}
	authCtx, cancel := context.WithCancel(m.ctx)
	m.authCancel = cancel
	ch := m.streamCh
	return func() tea.Msg {
		err := m.svc.LoginEmail(authCtx, email, password, false, func(ev backend.AuthEvent) {
			select {
			case ch <- authEventMsg{event: ev}:
			default:
			}
		})
		if err != nil && authCtx.Err() == nil {
			ch <- authEventMsg{event: backend.AuthEvent{State: backend.AuthError, Err: err, Message: err.Error()}}
		}
		return nil
	}
}

func (m *AppModel) loadChatsCmd() tea.Cmd {
	m.chatsLoading = true
	return func() tea.Msg {
		chats, err := m.svc.ListChats(m.ctx, true)
		return chatsLoadedMsg{chats: chats, err: err}
	}
}

func (m *AppModel) loadHistoryCmd(chatID string) tea.Cmd {
	m.historyLoading[chatID] = true
	delete(m.historyErr, chatID)
	return func() tea.Msg {
		page, err := m.svc.LoadHistoryPage(m.ctx, chatID, 100, "")
		if err != nil {
			return historyLoadedMsg{chatID: chatID, err: err}
		}
		return historyLoadedMsg{
			chatID:     chatID,
			msgs:       page.Messages,
			nextCursor: page.NextCursor,
			exhausted:  page.Exhausted,
		}
	}
}

func (m *AppModel) loadOlderHistoryCmd(chatID string) tea.Cmd {
	if chatID == "" || m.historyLoading[chatID] || m.historyExhausted[chatID] {
		return nil
	}
	cursor := m.historyCursor[chatID]
	if cursor == "" {
		return nil
	}
	m.historyLoading[chatID] = true
	return func() tea.Msg {
		page, err := m.svc.LoadHistoryPage(m.ctx, chatID, 100, cursor)
		if err != nil {
			return historyLoadedMsg{chatID: chatID, older: true, err: err}
		}
		return historyLoadedMsg{
			chatID:     chatID,
			msgs:       page.Messages,
			nextCursor: page.NextCursor,
			exhausted:  page.Exhausted,
			older:      true,
		}
	}
}

func (m *AppModel) loadDetailsCmd(chatID string) tea.Cmd {
	m.detailsLoading = true
	return func() tea.Msg {
		d, err := m.svc.LoadDetails(m.ctx, chatID)
		return detailsLoadedMsg{chatID: chatID, details: d, err: err}
	}
}

func (m *AppModel) startWatcherCmd() tea.Cmd {
	if m.watcherStarted {
		return nil
	}
	m.watcherStarted = true
	ch := m.streamCh
	return func() tea.Msg {
		_ = m.svc.RunWatcher(m.ctx, func(ev backend.WatchEvent) {
			select {
			case ch <- watchEventMsg{event: ev}:
			default:
			}
		})
		return nil
	}
}

func (m *AppModel) showToast(msg string, isErr bool) tea.Cmd {
	m.toast = msg
	m.toastIsErr = isErr
	m.toastGen++
	gen := m.toastGen
	return tea.Tick(3*time.Second, func(time.Time) tea.Msg {
		return toastExpiredMsg{gen: gen}
	})
}

func (m *AppModel) setFocus(f Focus) {
	if m.modal != ModalNone {
		return
	}
	m.focus = f
	if f == FocusComposer && m.activeChatID != "" {
		m.composer.Focus()
	} else {
		m.composer.Blur()
	}
}

func (m *AppModel) nearHistoryTop() bool {
	return m.oldestVisibleMsgIdx <= 5
}

func (m *AppModel) activeChat() *backend.Chat {
	if m.activeChatID == "" {
		return nil
	}
	for i := range m.chats {
		if m.chats[i].ID == m.activeChatID {
			return &m.chats[i]
		}
	}
	return nil
}

func (m *AppModel) visibleChats() []backend.Chat {
	if strings.TrimSpace(m.chatFilter) == "" {
		return m.chats
	}
	q := strings.ToLower(strings.TrimSpace(m.chatFilter))
	var out []backend.Chat
	for _, c := range m.chats {
		if strings.Contains(strings.ToLower(c.Title), q) || strings.Contains(strings.ToLower(c.ID), q) {
			out = append(out, c)
		}
	}
	return out
}

func (m *AppModel) selectedMessage() *backend.Message {
	msgs := m.messages[m.activeChatID]
	if m.msgFocusIdx < 0 || m.msgFocusIdx >= len(msgs) {
		return nil
	}
	return &msgs[m.msgFocusIdx]
}

func (m *AppModel) mergeMessage(chatID string, msg backend.Message) {
	list := m.messages[chatID]
	for i := range list {
		if list[i].ID == msg.ID {
			list[i] = msg
			m.messages[chatID] = list
			return
		}
	}
	m.messages[chatID] = append(list, msg)
}

func (m *AppModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, nil

	case streamMsg:
		var cmds []tea.Cmd
		cmds = append(cmds, waitStreamCmd(m.streamCh))
		if msg.payload != nil {
			_, cmd := m.Update(msg.payload)
			if cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
		return m, tea.Batch(cmds...)

	case toastExpiredMsg:
		if msg.gen == m.toastGen {
			m.toast = ""
		}
		return m, nil

	case sessionCheckMsg:
		if msg.err != nil {
			m.auth = backend.AuthEvent{State: backend.AuthError, Err: msg.err, Message: msg.err.Error()}
			m.modal = ModalAuth
			return m, nil
		}
		if !msg.ok {
			m.auth = backend.AuthEvent{State: backend.AuthRequired, Message: "Sign in to LINE"}
			m.modal = ModalAuth
			m.authModeQR = true
			return m, m.startQRLoginCmd()
		}
		m.auth = backend.AuthEvent{State: backend.AuthReady}
		m.modal = ModalNone
		return m, tea.Batch(m.loadChatsCmd(), m.startWatcherCmd())

	case authEventMsg:
		m.auth = msg.event
		if msg.event.State == backend.AuthReady {
			m.passwordInput.SetValue("")
			m.modal = ModalNone
			return m, tea.Batch(
				m.showToast(msg.event.Message, false),
				m.loadChatsCmd(),
				m.startWatcherCmd(),
			)
		}
		return m, nil

	case watchEventMsg:
		ev := msg.event
		if ev.Connection != 0 {
			m.connection = ev.Connection
		}
		switch ev.Kind {
		case "connection":
			m.connection = ev.Connection
		case "resync_required":
			return m, m.loadChatsCmd()
		case "message":
			m.connection = backend.ConnectionOnline
			if ev.Message != nil {
				m.mergeMessage(ev.ChatID, *ev.Message)
				for i := range m.chats {
					if m.chats[i].ID == ev.ChatID {
						m.chats[i].LastMessage = ev.Message.Text
						m.chats[i].LastMessageAt = ev.Message.SentAt.UnixMilli()
						if ev.ChatID != m.activeChatID && !ev.Message.IsOutgoing {
							m.chats[i].UnreadCount++
							m.chats[i].UnreadKnown = true
						}
						break
					}
				}
			}
		case "error":
			m.connection = backend.ConnectionOffline
			if ev.Err != nil {
				return m, m.showToast(ev.Err.Error(), true)
			}
		}
		return m, nil

	case chatsLoadedMsg:
		m.chatsLoading = false
		m.chatsLoaded = true
		if msg.err != nil {
			m.chatsErr = msg.err.Error()
			return m, nil
		}
		m.chatsErr = ""
		m.chats = msg.chats
		if m.chatFocusIdx >= len(m.chats) {
			m.chatFocusIdx = max(0, len(m.chats)-1)
		}
		return m, nil

	case historyLoadedMsg:
		m.historyLoading[msg.chatID] = false
		if msg.err != nil {
			m.historyErr[msg.chatID] = msg.err.Error()
			return m, nil
		}
		delete(m.historyErr, msg.chatID)
		m.historyCursor[msg.chatID] = msg.nextCursor
		m.historyExhausted[msg.chatID] = msg.exhausted
		if msg.older {
			existing := m.messages[msg.chatID]
			seen := make(map[string]bool, len(existing))
			for _, em := range existing {
				seen[em.ID] = true
			}
			var older []backend.Message
			for _, om := range msg.msgs {
				if !seen[om.ID] {
					seen[om.ID] = true
					older = append(older, om)
				}
			}
			if len(older) > 0 {
				m.messages[msg.chatID] = append(older, existing...)
				if msg.chatID == m.activeChatID && m.msgFocusIdx >= 0 {
					m.msgFocusIdx += len(older)
				}
			}
			return m, nil
		}
		m.messages[msg.chatID] = msg.msgs
		if msg.chatID == m.activeChatID {
			if len(msg.msgs) > 0 {
				m.msgFocusIdx = len(msg.msgs) - 1
			} else {
				m.msgFocusIdx = -1
			}
			m.msgScroll = 0
			m.ensureFocusVisible = false
		}
		return m, nil

	case detailsLoadedMsg:
		m.detailsLoading = false
		if msg.err != nil {
			return m, m.showToast(msg.err.Error(), true)
		}
		if msg.details != nil {
			m.details[msg.chatID] = msg.details
		}
		return m, nil

	case sendResultMsg:
		list := m.messages[msg.chatID]
		for i := range list {
			if list[i].ID == msg.tempID {
				if msg.err != nil {
					list[i].SendState = backend.SendFailed
					list[i].Error = msg.err.Error()
					m.messages[msg.chatID] = list
					return m, m.showToast("Send failed: "+msg.err.Error(), true)
				}
				if msg.msg != nil {
					list[i] = *msg.msg
					m.messages[msg.chatID] = list
				}
				return m, nil
			}
		}
		if msg.err == nil && msg.msg != nil {
			m.mergeMessage(msg.chatID, *msg.msg)
		}
		return m, nil

	case actionResultMsg:
		if msg.err != nil {
			return m, m.showToast(msg.err.Error(), true)
		}
		if msg.label != "" {
			return m, m.showToast(msg.label, false)
		}
		return m, nil

	case downloadResultMsg:
		if msg.err != nil {
			return m, m.showToast("Download failed: "+msg.err.Error(), true)
		}
		return m, m.showToast("Saved to "+msg.path, false)

	case tea.MouseClickMsg:
		return m.handleMouseClick(msg)

	case tea.MouseWheelMsg:
		return m.handleMouseWheel(msg)

	case tea.KeyPressMsg:
		return m.handleKey(msg)
	}

	return m, nil
}

func (m *AppModel) handleMouseClick(msg tea.MouseClickMsg) (tea.Model, tea.Cmd) {
	if msg.Button != tea.MouseLeft || m.modal != ModalNone {
		return m, nil
	}
	pt := image.Pt(msg.X, msg.Y)
	layout := ComputeLayout(m.width, m.height, m.detailsOpen, m.focus)

	now := time.Now()
	hitID := ""
	isDouble := false
	recordClick := func(id string) bool {
		hitID = id
		isDouble = id != "" && id == m.lastClickID && now.Sub(m.lastClickAt) <= 400*time.Millisecond
		m.lastClickID = hitID
		m.lastClickAt = now
		return isDouble
	}

	if pt.In(layout.Chats) {
		m.setFocus(FocusChats)
		inner := layout.Chats.Inset(1)
		chats := m.visibleChats()
		if pt.In(inner) && len(chats) > 0 {
			const rowH = 2
			capacity := max(0, inner.Dy()/rowH)
			start := 0
			if m.chatFocusIdx >= capacity && capacity > 0 {
				start = m.chatFocusIdx - capacity + 1
			}
			idx := start + (pt.Y-inner.Min.Y)/rowH
			if idx >= 0 && idx < len(chats) {
				m.chatFocusIdx = idx
				if recordClick("chat:" + chats[idx].ID) {
					return m.activateFocusedRow()
				}
				return m, nil
			}
		}
		recordClick("pane:chats")
		return m, nil
	}

	if pt.In(layout.Details) {
		if pt.Y == layout.Details.Min.Y && pt.X == layout.Details.Max.X-2 {
			m.detailsOpen = false
			m.setFocus(FocusConversation)
			return m, nil
		}
		m.setFocus(FocusDetails)
		recordClick("pane:details")
		return m, nil
	}

	if pt.In(layout.Conversation) {
		if m.activeChatID != "" && !m.detailsOpen && pt.Y == layout.Conversation.Min.Y && pt.X == layout.Conversation.Max.X-2 {
			m.detailsOpen = true
			return m, m.loadDetailsCmd(m.activeChatID)
		}
		inner := layout.Conversation.Inset(1)
		if m.activeChatID != "" && pt.In(inner) {
			compH := 3
			if m.replyTarget != nil && m.replyTarget.ChatID == m.activeChatID {
				compH = 4
			}
			compH = min(compH, max(1, inner.Dy()-2))
			compMinY := inner.Max.Y - compH
			if pt.Y >= compMinY {
				if m.replyTarget != nil && m.replyTarget.ChatID == m.activeChatID && pt.Y == compMinY+1 && pt.X >= inner.Max.X-3 {
					m.replyTarget = nil
					return m, nil
				}
				m.setFocus(FocusComposer)
				recordClick("composer")
				return m, nil
			}
		}
		m.setFocus(FocusConversation)
		recordClick("pane:conversation")
		return m, nil
	}
	return m, nil
}

func (m *AppModel) handleMouseWheel(msg tea.MouseWheelMsg) (tea.Model, tea.Cmd) {
	if m.modal != ModalNone {
		return m, nil
	}
	pt := image.Pt(msg.X, msg.Y)
	layout := ComputeLayout(m.width, m.height, m.detailsOpen, m.focus)

	if pt.In(layout.Chats) {
		chats := m.visibleChats()
		if msg.Button == tea.MouseWheelUp && m.chatFocusIdx > 0 {
			m.chatFocusIdx--
		} else if msg.Button == tea.MouseWheelDown && m.chatFocusIdx < len(chats)-1 {
			m.chatFocusIdx++
		}
		return m, nil
	}

	if pt.In(layout.Conversation) && m.activeChatID != "" {
		if msg.Button == tea.MouseWheelUp {
			m.msgScroll += 3
			m.ensureFocusVisible = false
			if m.nearHistoryTop() {
				return m, m.loadOlderHistoryCmd(m.activeChatID)
			}
		} else if msg.Button == tea.MouseWheelDown {
			m.msgScroll = max(0, m.msgScroll-3)
			m.ensureFocusVisible = false
		}
	}
	return m, nil
}

func (m *AppModel) activateFocusedRow() (tea.Model, tea.Cmd) {
	switch m.focus {
	case FocusChats:
		return m, m.openFocusedChat()
	case FocusConversation:
		if m.selectedMessage() != nil {
			m.modal = ModalMessageActions
			m.modalIdx = 0
		}
		return m, nil
	}
	return m, nil
}

func (m *AppModel) openFocusedChat() tea.Cmd {
	chats := m.visibleChats()
	if m.chatFocusIdx < 0 || m.chatFocusIdx >= len(chats) {
		return nil
	}
	c := chats[m.chatFocusIdx]
	m.activeChatID = c.ID
	m.replyTarget = nil
	m.msgScroll = 0
	if msgs := m.messages[c.ID]; len(msgs) > 0 {
		m.msgFocusIdx = len(msgs) - 1
	} else {
		m.msgFocusIdx = -1
	}
	cmds := []tea.Cmd{m.loadHistoryCmd(c.ID)}
	if m.detailsOpen {
		cmds = append(cmds, m.loadDetailsCmd(c.ID))
	}
	return tea.Batch(cmds...)
}

func (m *AppModel) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	ks := msg.String()
	if ks == "ctrl+c" {
		if m.authCancel != nil {
			m.authCancel()
		}
		return m, tea.Quit
	}

	if m.modal != ModalNone {
		return m.handleModalKey(msg)
	}

	if m.focus == FocusComposer {
		switch ks {
		case "esc":
			m.setFocus(FocusConversation)
			return m, nil
		case "ctrl+o":
			m.openFileSendModal()
			return m, nil
		case "enter":
			return m, m.sendComposerText()
		case "shift+enter", "ctrl+j":
			m.composer.InsertString("\n")
			return m, nil
		default:
			var cmd tea.Cmd
			m.composer, cmd = m.composer.Update(msg)
			return m, cmd
		}
	}

	switch ks {
	case "tab", "l", "right":
		m.cycleFocus(1)
		return m, nil
	case "shift+tab", "h", "left":
		m.cycleFocus(-1)
		return m, nil
	case "K", "f2":
		m.detailsOpen = !m.detailsOpen
		if m.detailsOpen && m.activeChatID != "" {
			return m, m.loadDetailsCmd(m.activeChatID)
		}
		return m, nil
	case "ctrl+o":
		if m.activeChatID != "" {
			m.openFileSendModal()
		}
		return m, nil
	}

	switch m.focus {
	case FocusChats:
		return m.handleChatsKey(ks)
	case FocusConversation:
		return m.handleConversationKey(ks)
	case FocusDetails:
		if ks == "esc" || ks == "q" {
			m.detailsOpen = false
			m.setFocus(FocusConversation)
		}
		return m, nil
	}
	return m, nil
}

func (m *AppModel) cycleFocus(dir int) {
	order := []Focus{FocusChats, FocusConversation}
	if m.detailsOpen {
		order = append(order, FocusDetails)
	}
	cur := 0
	for i, f := range order {
		if f == m.focus {
			cur = i
			break
		}
	}
	next := (cur + dir + len(order)) % len(order)
	m.setFocus(order[next])
}

func (m *AppModel) handleChatsKey(ks string) (tea.Model, tea.Cmd) {
	chats := m.visibleChats()
	switch ks {
	case "j", "down":
		if m.chatFocusIdx < len(chats)-1 {
			m.chatFocusIdx++
		}
	case "k", "up":
		if m.chatFocusIdx > 0 {
			m.chatFocusIdx--
		}
	case "enter":
		cmd := m.openFocusedChat()
		if layoutMode(m.width, m.height) == LayoutNarrow {
			m.setFocus(FocusConversation)
		}
		return m, cmd
	case "/":
		m.modal = ModalChatSearch
		m.searchInput.SetValue(m.chatFilter)
		m.searchInput.Focus()
	case "u":
		for i := 1; i <= len(chats); i++ {
			idx := (m.chatFocusIdx + i) % len(chats)
			if chats[idx].UnreadCount > 0 {
				m.chatFocusIdx = idx
				break
			}
		}
	case "r":
		return m, m.loadChatsCmd()
	case "i":
		if m.activeChatID != "" {
			m.setFocus(FocusComposer)
		}
	}
	return m, nil
}

func (m *AppModel) handleConversationKey(ks string) (tea.Model, tea.Cmd) {
	msgs := m.messages[m.activeChatID]
	switch ks {
	case "i":
		if m.activeChatID != "" {
			m.setFocus(FocusComposer)
		}
	case "j", "down":
		if len(msgs) > 0 && m.msgFocusIdx < len(msgs)-1 {
			m.msgFocusIdx++
			m.ensureFocusVisible = true
		}
	case "k", "up":
		if len(msgs) > 0 {
			if m.msgFocusIdx < 0 {
				m.msgFocusIdx = len(msgs) - 1
			} else if m.msgFocusIdx > 0 {
				m.msgFocusIdx--
			}
			m.ensureFocusVisible = true
			if m.msgFocusIdx <= 5 {
				return m, m.loadOlderHistoryCmd(m.activeChatID)
			}
		}
	case "ctrl+u", "pgup":
		m.msgScroll += max(5, m.msgHistHeight/2)
		m.ensureFocusVisible = false
		if m.nearHistoryTop() {
			return m, m.loadOlderHistoryCmd(m.activeChatID)
		}
	case "ctrl+d", "pgdown":
		m.msgScroll = max(0, m.msgScroll-max(5, m.msgHistHeight/2))
		m.ensureFocusVisible = false
	case "enter":
		if m.selectedMessage() != nil {
			m.modal = ModalMessageActions
			m.modalIdx = 0
		}
	case "r":
		if sel := m.selectedMessage(); sel != nil {
			cp := *sel
			m.replyTarget = &cp
			m.setFocus(FocusComposer)
		}
	case "a":
		if m.selectedMessage() != nil {
			m.modal = ModalReactionPicker
			m.modalIdx = 0
		}
	case "esc":
		if m.replyTarget != nil {
			m.replyTarget = nil
		} else if layoutMode(m.width, m.height) == LayoutNarrow {
			m.setFocus(FocusChats)
		}
	case "R":
		if m.activeChatID != "" {
			return m, m.loadHistoryCmd(m.activeChatID)
		}
	case "m":
		if m.activeChatID != "" {
			chatID := m.activeChatID
			return m, func() tea.Msg {
				err := m.svc.MarkRead(m.ctx, chatID, "")
				return actionResultMsg{label: "Marked as read", err: err}
			}
		}
	}
	return m, nil
}

func (m *AppModel) openFileSendModal() {
	m.modal = ModalFileSend
	m.fileInput.SetValue("")
	m.fileInput.Focus()
}

func (m *AppModel) sendComposerText() tea.Cmd {
	text := strings.TrimSpace(m.composer.Value())
	if text == "" || m.activeChatID == "" {
		return nil
	}
	chatID := m.activeChatID
	replyTo := ""
	if m.replyTarget != nil {
		replyTo = m.replyTarget.ID
	}
	m.composer.SetValue("")
	m.replyTarget = nil

	m.tempSeq++
	tempID := fmt.Sprintf("pending-%d", m.tempSeq)
	m.mergeMessage(chatID, backend.Message{
		ID:         tempID,
		ChatID:     chatID,
		SenderName: "You",
		IsOutgoing: true,
		SentAt:     time.Now(),
		Kind:       "text",
		Text:       text,
		ReplyToID:  replyTo,
		SendState:  backend.SendPending,
	})
	m.msgFocusIdx = len(m.messages[chatID]) - 1
	m.msgScroll = 0

	return func() tea.Msg {
		sent, err := m.svc.SendText(m.ctx, chatID, text, replyTo)
		return sendResultMsg{chatID: chatID, tempID: tempID, msg: sent, err: err}
	}
}

func (m *AppModel) handleModalKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	ks := msg.String()
	switch m.modal {
	case ModalAuth:
		if ks == "tab" {
			if m.authModeQR {
				m.authModeQR = false
				if m.authCancel != nil {
					m.authCancel()
				}
				m.authEmailIdx = 0
				m.emailInput.Focus()
				m.passwordInput.Blur()
			} else {
				m.authModeQR = true
				m.emailInput.Blur()
				m.passwordInput.Blur()
				return m, m.startQRLoginCmd()
			}
			return m, nil
		}
		if !m.authModeQR {
			switch ks {
			case "up", "down":
				if m.authEmailIdx == 0 {
					m.authEmailIdx = 1
					m.emailInput.Blur()
					m.passwordInput.Focus()
				} else {
					m.authEmailIdx = 0
					m.passwordInput.Blur()
					m.emailInput.Focus()
				}
				return m, nil
			case "enter":
				if m.authEmailIdx == 0 {
					m.authEmailIdx = 1
					m.emailInput.Blur()
					m.passwordInput.Focus()
					return m, nil
				}
				email := strings.TrimSpace(m.emailInput.Value())
				pass := m.passwordInput.Value()
				if email == "" || pass == "" {
					m.auth = backend.AuthEvent{State: backend.AuthError, Message: "Email and password are required"}
					return m, nil
				}
				m.auth = backend.AuthEvent{State: backend.AuthChecking, Message: "Signing in..."}
				return m, m.startEmailLoginCmd(email, pass)
			default:
				var cmd tea.Cmd
				if m.authEmailIdx == 0 {
					m.emailInput, cmd = m.emailInput.Update(msg)
				} else {
					m.passwordInput, cmd = m.passwordInput.Update(msg)
				}
				return m, cmd
			}
		}
		if ks == "r" && m.authModeQR {
			return m, m.startQRLoginCmd()
		}
		return m, nil

	case ModalChatSearch:
		switch ks {
		case "esc":
			m.modal = ModalNone
			m.searchInput.Blur()
			return m, nil
		case "enter":
			m.chatFilter = m.searchInput.Value()
			m.chatFocusIdx = 0
			m.modal = ModalNone
			m.searchInput.Blur()
			return m, nil
		default:
			var cmd tea.Cmd
			m.searchInput, cmd = m.searchInput.Update(msg)
			m.chatFilter = m.searchInput.Value()
			m.chatFocusIdx = 0
			return m, cmd
		}

	case ModalFileSend:
		switch ks {
		case "esc":
			m.modal = ModalNone
			m.fileInput.Blur()
			return m, nil
		case "enter":
			path := strings.TrimSpace(m.fileInput.Value())
			m.modal = ModalNone
			m.fileInput.Blur()
			if path == "" || m.activeChatID == "" {
				return m, nil
			}
			chatID := m.activeChatID
			replyTo := ""
			if m.replyTarget != nil {
				replyTo = m.replyTarget.ID
				m.replyTarget = nil
			}
			m.tempSeq++
			tempID := fmt.Sprintf("pending-%d", m.tempSeq)
			m.mergeMessage(chatID, backend.Message{
				ID:         tempID,
				ChatID:     chatID,
				SenderName: "You",
				IsOutgoing: true,
				SentAt:     time.Now(),
				Kind:       "file",
				Text:       "[Sending file: " + path + "]",
				SendState:  backend.SendPending,
			})
			return m, func() tea.Msg {
				sent, err := m.svc.SendFile(m.ctx, chatID, path, replyTo)
				return sendResultMsg{chatID: chatID, tempID: tempID, msg: sent, err: err}
			}
		default:
			var cmd tea.Cmd
			m.fileInput, cmd = m.fileInput.Update(msg)
			return m, cmd
		}

	case ModalMessageActions:
		sel := m.selectedMessage()
		if sel == nil || ks == "esc" || ks == "q" {
			m.modal = ModalNone
			return m, nil
		}
		switch ks {
		case "j", "down":
			m.modalIdx = (m.modalIdx + 1) % 5
		case "k", "up":
			m.modalIdx = (m.modalIdx + 4) % 5
		case "r":
			cp := *sel
			m.replyTarget = &cp
			m.modal = ModalNone
			m.setFocus(FocusComposer)
		case "a":
			m.modal = ModalReactionPicker
			m.modalIdx = 0
		case "y":
			m.modal = ModalNone
			if copyToClipboard(sel.Text) {
				return m, m.showToast("Copied to clipboard", false)
			}
			return m, m.showToast("Clipboard tool (wl-copy/xclip) unavailable", true)
		case "v":
			m.modal = ModalNone
			chatID, msgID := m.activeChatID, sel.ID
			return m, func() tea.Msg {
				p, err := m.svc.DownloadFile(m.ctx, chatID, msgID, "")
				return downloadResultMsg{path: p, err: err}
			}
		case "D":
			m.modal = ModalNone
			if !sel.IsOutgoing {
				return m, m.showToast("Only your own messages can be unsent", true)
			}
			chatID, msgID := m.activeChatID, sel.ID
			return m, func() tea.Msg {
				err := m.svc.Unsend(m.ctx, chatID, msgID)
				return actionResultMsg{label: "Message unsent", err: err}
			}
		case "enter":
			switch m.modalIdx {
			case 0:
				return m.handleModalKey(tea.KeyPressMsg{Code: 'r', Text: "r"})
			case 1:
				return m.handleModalKey(tea.KeyPressMsg{Code: 'a', Text: "a"})
			case 2:
				return m.handleModalKey(tea.KeyPressMsg{Code: 'y', Text: "y"})
			case 3:
				return m.handleModalKey(tea.KeyPressMsg{Code: 'v', Text: "v"})
			case 4:
				return m.handleModalKey(tea.KeyPressMsg{Code: 'D', Text: "D"})
			}
		}
		return m, nil

	case ModalReactionPicker:
		sel := m.selectedMessage()
		if sel == nil || ks == "esc" || ks == "q" {
			m.modal = ModalNone
			return m, nil
		}
		reactionOrder := []int{2, 3, 4, 5, 6, 7}
		switch ks {
		case "j", "down":
			m.modalIdx = (m.modalIdx + 1) % (len(reactionOrder) + 1)
		case "k", "up":
			m.modalIdx = (m.modalIdx + len(reactionOrder)) % (len(reactionOrder) + 1)
		case "x":
			m.modal = ModalNone
			chatID, msgID := m.activeChatID, sel.ID
			return m, func() tea.Msg {
				err := m.svc.React(m.ctx, chatID, msgID, "", true)
				return actionResultMsg{label: "Reaction removed", err: err}
			}
		case "enter":
			m.modal = ModalNone
			chatID, msgID := m.activeChatID, sel.ID
			if m.modalIdx == len(reactionOrder) {
				return m, func() tea.Msg {
					err := m.svc.React(m.ctx, chatID, msgID, "", true)
					return actionResultMsg{label: "Reaction removed", err: err}
				}
			}
			rt := reactionOrder[m.modalIdx]
			name := strings.ToLower(line.PredefinedReactionName[rt])
			return m, func() tea.Msg {
				err := m.svc.React(m.ctx, chatID, msgID, name, false)
				return actionResultMsg{label: "Reacted " + line.PredefinedReactionEmoji[rt], err: err}
			}
		}
		return m, nil
	}
	return m, nil
}
