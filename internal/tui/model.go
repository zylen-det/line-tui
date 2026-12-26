package tui

import (
	"container/list"
	"context"
	"fmt"
	"image"
	"strings"
	"time"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/zylen-det/line-tui/internal/backend"
	"github.com/zylen-det/line-tui/pkg/line"
)

type ModalKind uint8

const (
	ModalNone ModalKind = iota
	ModalAuth
	ModalMessageActions
	ModalReactionPicker
	ModalFileSend
	ModalChatSearch
	ModalImageViewer
	ModalStickerPicker
	ModalChatActions
	ModalContacts
	ModalInvites
	ModalMsgSearch
	ModalUserProfile
)

type stickerPreset struct {
	Label     string
	PackageID string
	StickerID string
}

var defaultStickers = []stickerPreset{
	{Label: "Brown & Cony — OK!", PackageID: "11537", StickerID: "52002734"},
	{Label: "Brown & Cony — Thank you", PackageID: "11537", StickerID: "52002735"},
	{Label: "Brown & Cony — Happy", PackageID: "11537", StickerID: "52002736"},
	{Label: "Brown & Cony — Haha", PackageID: "11537", StickerID: "52002737"},
	{Label: "Brown & Cony — Love", PackageID: "11537", StickerID: "52002738"},
	{Label: "Brown & Cony — Shy", PackageID: "11537", StickerID: "52002739"},
	{Label: "Brown & Cony — Good", PackageID: "11537", StickerID: "52002740"},
	{Label: "Brown & Cony — Cheer", PackageID: "11537", StickerID: "52002741"},
	{Label: "Brown & Cony — Sorry", PackageID: "11537", StickerID: "52002744"},
	{Label: "Brown & Cony — Cry", PackageID: "11537", StickerID: "52002748"},
}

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
	thumbLoadedMsg struct {
		chatID string
		msgID  string
		single thumbBlock
		album  thumbBlock
		srcW   int
		srcH   int
		err    error
	}
	stickerThumbLoadedMsg struct {
		key   string
		proto ImageProtocol
		block thumbBlock
		err   error
	}
	viewerLoadedMsg struct {
		chatID string
		msgID  string
		proto  ImageProtocol
		maxW   int
		maxH   int
		block  thumbBlock
		srcW   int
		srcH   int
		err    error
	}
	toastExpiredMsg struct {
		gen uint64
	}
	contactsLoadedMsg struct {
		contacts []backend.Contact
		err      error
	}
	invitesLoadedMsg struct {
		invites []backend.Invitation
		err     error
	}
	userProfileLoadedMsg struct {
		profile    *backend.UserProfile
		avatarRows []string
		err        error
	}
	avatarLoadedMsg struct {
		chatID      string
		avatarPath  string
		listRows    []string
		msgRows     []string
		detailsRows []string
		err         error
	}
	flushGfxMsg struct{}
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

	// Inline image thumbnail cache, graphics protocol, & viewer state
	thumbCache         map[string]*thumbEntry
	thumbLRU           *list.List
	stickerThumbCache  map[string]*stickerThumbEntry
	avatarCache        map[string]*avatarEntry
	thumbFetchSem      chan struct{}
	thumbDecodeSem     chan struct{}
	imageProtocol      ImageProtocol
	imageQuality       ImageQuality
	nextKittyID        uint32
	activeKittyIDs     []uint32
	lastPlacements     []inlinePlacement
	pendingGfxSeq      string
	lastGfxSeq         string
	lastRenderedScroll int
	gfxOut             *GraphicsOutput
	viewerChatID       string
	viewerMsgID        string

	// Composer
	composer textarea.Model

	// Details
	details        map[string]*backend.ChatDetails
	detailsLoading bool
	detailsScroll  int

	// Chat & message filters / lists
	chatUnreadOnly bool
	contacts       []backend.Contact
	contactsLoaded bool
	invites        []backend.Invitation
	invitesLoaded  bool

	// Modals
	modal                 ModalKind
	modalIdx              int
	stickerPickerFirstRow int
	fileInput             textinput.Model
	searchInput           textinput.Model
	userProfile           *backend.UserProfile
	userProfileLoading    bool
	userProfileAvatar     []string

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
	comp.Placeholder = "[i] to type..."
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
		thumbCache:       make(map[string]*thumbEntry),
		thumbLRU:         list.New(),
		avatarCache:      make(map[string]*avatarEntry),
		thumbFetchSem:    make(chan struct{}, maxConcurrentThumbFetch),
		thumbDecodeSem:   make(chan struct{}, maxConcurrentThumbDecode),
		imageProtocol:    detectImageProtocolFromEnv(),
		imageQuality:     detectImageQualityFromEnv(),
		nextKittyID:      1,
		composer:         comp,
		fileInput:        fileIn,
		searchInput:      searchIn,
		msgFocusIdx:      -1,
		streamCh:         make(chan tea.Msg, 64),
	}
}

// SetGraphicsOutput attaches a synchronized terminal output wrapper for
// Kitty/iTerm2 inline graphics.
func (m *AppModel) SetGraphicsOutput(out *GraphicsOutput) {
	m.gfxOut = out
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
		m.composer.Placeholder = "Message..."
		m.composer.Focus()
	} else {
		m.composer.Placeholder = "[i] to type..."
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
	q := strings.ToLower(strings.TrimSpace(m.chatFilter))
	if q == "" && !m.chatUnreadOnly {
		return m.chats
	}
	var out []backend.Chat
	for _, c := range m.chats {
		if m.chatUnreadOnly && c.UnreadCount <= 0 {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(c.Title), q) && !strings.Contains(strings.ToLower(c.ID), q) {
			continue
		}
		out = append(out, c)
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
	if _, ok := msg.(flushGfxMsg); ok {
		var cmds []tea.Cmd
		if m.msgScroll != m.lastRenderedScroll {
			m.lastRenderedScroll = m.msgScroll
			if thumbCmd := m.requestVisibleThumbnailsCmd(); thumbCmd != nil {
				cmds = append(cmds, thumbCmd)
			}
		}
		seq := m.pendingGfxSeq
		m.pendingGfxSeq = ""
		if m.gfxOut == nil && seq != "" && seq != m.lastGfxSeq {
			m.lastGfxSeq = seq
			cmds = append(cmds, tea.Raw(seq))
		}
		if len(cmds) == 0 {
			return m, nil
		}
		return m, tea.Batch(cmds...)
	}
	next, cmd := m.updateCore(msg)
	if _, isRaw := msg.(tea.RawMsg); !isRaw && (m.ensureFocusVisible || m.msgScroll != m.lastRenderedScroll || m.imageProtocol != ProtoHalfblocks || len(m.activeKittyIDs) > 0 || m.lastGfxSeq != "") {
		flushCmd := func() tea.Msg { return flushGfxMsg{} }
		if cmd == nil {
			cmd = flushCmd
		} else {
			cmd = tea.Batch(cmd, flushCmd)
		}
	}
	return next, cmd
}

func (m *AppModel) updateCore(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, m.requestVisibleThumbnailsCmd()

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
				if ev.ChatID == m.activeChatID && isVisualMedia(*ev.Message) {
					return m, m.requestVisibleThumbnailsCmd()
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
		return m, m.requestVisibleAvatarsCmd()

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
			return m, m.requestVisibleThumbnailsCmd()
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
		return m, m.requestVisibleThumbnailsCmd()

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
					m.transferThumbEntry(msg.chatID, msg.tempID, msg.msg.ID)
					if msg.chatID == m.activeChatID && isVisualMedia(*msg.msg) {
						return m, m.requestVisibleThumbnailsCmd()
					}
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

	case contactsLoadedMsg:
		m.contactsLoaded = true
		if msg.err != nil {
			return m, m.showToast("Contacts: "+msg.err.Error(), true)
		}
		m.contacts = msg.contacts
		return m, nil

	case invitesLoadedMsg:
		m.invitesLoaded = true
		if msg.err != nil {
			return m, m.showToast("Invites: "+msg.err.Error(), true)
		}
		m.invites = msg.invites
		return m, nil

	case userProfileLoadedMsg:
		m.userProfileLoading = false
		if msg.err != nil {
			m.modal = ModalNone
			return m, m.showToast("Profile: "+msg.err.Error(), true)
		}
		m.userProfile = msg.profile
		m.userProfileAvatar = msg.avatarRows
		return m, nil

	case thumbLoadedMsg:
		m.storeThumbResult(msg)
		return m, nil

	case stickerThumbLoadedMsg:
		m.storeStickerThumbResult(msg)
		return m, nil

	case avatarLoadedMsg:
		m.storeAvatarResult(msg)
		return m, nil

	case viewerLoadedMsg:
		m.storeViewerResult(msg)
		return m, nil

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
	if msg.Button != tea.MouseLeft {
		return m, nil
	}
	pt := image.Pt(msg.X, msg.Y)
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

	if m.modal == ModalStickerPicker {
		return m.handleStickerPickerMouseClick(pt, recordClick)
	}
	if m.modal != ModalNone {
		return m, nil
	}
	layout := ComputeLayout(m.width, m.height, m.detailsOpen, m.focus)

	if pt.In(layout.Chats) {
		m.setFocus(FocusChats)
		inner := layout.Chats.Inset(1)
		chats := m.visibleChats()
		if pt.In(inner) && len(chats) > 0 {
			const rowH = 4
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
				// Handle clicks on [Sticker] [File] [Send] buttons on the first composer input row.
				btnRow := compMinY + 1
				if m.replyTarget != nil && m.replyTarget.ChatID == m.activeChatID {
					btnRow++
				}
				if pt.Y == btnRow {
					sendStart := inner.Max.X - len("[Send]")
					fileStart := sendStart - 1 - len("[File]")
					stkStart := fileStart - 1 - len("[Sticker]")
					if pt.X >= sendStart {
						return m, m.sendComposerText()
					}
					if pt.X >= fileStart {
						m.openFileSendModal()
						return m, nil
					}
					if pt.X >= stkStart {
						return m, m.openStickerPickerModal()
					}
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
	if m.modal == ModalStickerPicker {
		stickers := m.availableStickers()
		_, _, columns, rows := stickerGridGeometry(m.width, m.height)
		if msg.Button == tea.MouseWheelUp {
			m.moveStickerSelection(-columns, len(stickers), columns, rows)
		} else if msg.Button == tea.MouseWheelDown {
			m.moveStickerSelection(columns, len(stickers), columns, rows)
		}
		return m, nil
	}
	if m.modal != ModalNone {
		return m, nil
	}
	pt := image.Pt(msg.X, msg.Y)
	layout := ComputeLayout(m.width, m.height, m.detailsOpen, m.focus)

	if pt.In(layout.Chats) {
		chats := m.visibleChats()
		if msg.Button == tea.MouseWheelUp && m.chatFocusIdx > 0 {
			m.chatFocusIdx--
			return m, m.requestVisibleAvatarsCmd()
		} else if msg.Button == tea.MouseWheelDown && m.chatFocusIdx < len(chats)-1 {
			m.chatFocusIdx++
			return m, m.requestVisibleAvatarsCmd()
		}
		return m, nil
	}

	if pt.In(layout.Conversation) && m.activeChatID != "" {
		if msg.Button == tea.MouseWheelUp {
			m.msgScroll += 3
			m.ensureFocusVisible = false
			if m.nearHistoryTop() {
				return m, tea.Batch(m.loadOlderHistoryCmd(m.activeChatID), m.requestVisibleThumbnailsCmd())
			}
			return m, m.requestVisibleThumbnailsCmd()
		} else if msg.Button == tea.MouseWheelDown {
			m.msgScroll = max(0, m.msgScroll-3)
			m.ensureFocusVisible = false
			return m, m.requestVisibleThumbnailsCmd()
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
	m.detailsScroll = 0
	if msgs := m.messages[c.ID]; len(msgs) > 0 {
		m.msgFocusIdx = len(msgs) - 1
	} else {
		m.msgFocusIdx = -1
	}
	cmds := []tea.Cmd{m.loadHistoryCmd(c.ID), m.requestVisibleThumbnailsCmd()}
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
		case "ctrl+s":
			return m, m.openStickerPickerModal()
		case "f2":
			m.detailsOpen = !m.detailsOpen
			if m.detailsOpen && m.activeChatID != "" {
				return m, m.loadDetailsCmd(m.activeChatID)
			}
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
		if !m.detailsOpen && m.focus == FocusDetails {
			m.setFocus(FocusConversation)
		}
		if m.detailsOpen && m.activeChatID != "" {
			return m, m.loadDetailsCmd(m.activeChatID)
		}
		return m, nil
	case "ctrl+o":
		if m.activeChatID != "" {
			m.openFileSendModal()
		}
		return m, nil
	case "ctrl+s":
		if m.activeChatID != "" {
			return m, m.openStickerPickerModal()
		}
		return m, nil
	}

	switch m.focus {
	case FocusChats:
		return m.handleChatsKey(ks)
	case FocusConversation:
		return m.handleConversationKey(ks)
	case FocusDetails:
		switch ks {
		case "esc", "q":
			m.detailsOpen = false
			m.setFocus(FocusConversation)
		case "i":
			if m.activeChatID != "" {
				m.detailsOpen = false
				m.setFocus(FocusComposer)
			}
		case "u":
			if ac := m.activeChat(); ac != nil && ac.Kind == backend.ChatDirect {
				return m, m.openUserProfileModal(ac.ID)
			}
		case "j", "down":
			m.detailsScroll++
		case "k", "up":
			m.detailsScroll = max(0, m.detailsScroll-1)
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
			return m, m.requestVisibleAvatarsCmd()
		}
	case "k", "up":
		if m.chatFocusIdx > 0 {
			m.chatFocusIdx--
			return m, m.requestVisibleAvatarsCmd()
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
	case "a":
		if m.chatFocusIdx >= 0 && m.chatFocusIdx < len(chats) {
			m.modal = ModalChatActions
			m.modalIdx = 0
		}
	case "U":
		m.chatUnreadOnly = !m.chatUnreadOnly
		m.chatFocusIdx = 0
	case "n", "c":
		return m, m.openContactsModal()
	case "I":
		return m, m.openInvitesModal()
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
			return m, m.requestVisibleThumbnailsCmd()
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
				return m, tea.Batch(m.loadOlderHistoryCmd(m.activeChatID), m.requestVisibleThumbnailsCmd())
			}
			return m, m.requestVisibleThumbnailsCmd()
		}
	case "ctrl+u", "pgup":
		m.msgScroll += max(5, m.msgHistHeight/2)
		m.ensureFocusVisible = false
		if m.nearHistoryTop() {
			return m, tea.Batch(m.loadOlderHistoryCmd(m.activeChatID), m.requestVisibleThumbnailsCmd())
		}
		return m, m.requestVisibleThumbnailsCmd()
	case "ctrl+d", "pgdown":
		m.msgScroll = max(0, m.msgScroll-max(5, m.msgHistHeight/2))
		m.ensureFocusVisible = false
		return m, m.requestVisibleThumbnailsCmd()
	case "enter":
		if m.selectedMessage() != nil {
			m.modal = ModalMessageActions
			m.modalIdx = 0
		}
	case "o":
		if sel := m.selectedMessage(); sel != nil && sel.Kind == "image" {
			return m, m.openImageViewer(m.activeChatID, sel.ID)
		}
		return m, m.showToast("Selected message is not an image", false)
	case "r":
		if sel := m.selectedMessage(); sel != nil {
			cp := *sel
			m.replyTarget = &cp
			m.setFocus(FocusComposer)
		}
	case "s":
		if m.activeChatID != "" {
			return m, m.openStickerPickerModal()
		}
	case "/":
		if m.activeChatID != "" {
			m.modal = ModalMsgSearch
			m.modalIdx = 0
			m.searchInput.SetValue("")
			m.searchInput.Focus()
		}
	case "I":
		return m, m.openInvitesModal()
	case "u":
		if sel := m.selectedMessage(); sel != nil && sel.SenderMID != "" {
			return m, m.openUserProfileModal(sel.SenderMID)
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

func (m *AppModel) openContactsModal() tea.Cmd {
	m.modal = ModalContacts
	m.modalIdx = 0
	m.searchInput.SetValue("")
	m.searchInput.Focus()
	if m.svc == nil {
		return nil
	}
	return func() tea.Msg {
		contacts, err := m.svc.ListContacts(m.ctx)
		return contactsLoadedMsg{contacts: contacts, err: err}
	}
}

func (m *AppModel) openUserProfileModal(mid string) tea.Cmd {
	if m.svc == nil {
		return nil
	}
	m.modal = ModalUserProfile
	m.userProfile = nil
	m.userProfileAvatar = nil
	m.userProfileLoading = true
	return func() tea.Msg {
		p, err := m.svc.LoadUserProfile(m.ctx, mid)
		if err != nil {
			return userProfileLoadedMsg{err: err}
		}
		var avRows []string
		if p != nil && p.AvatarPath != "" {
			if data, dlErr := m.svc.DownloadAvatar(m.ctx, p.AvatarPath); dlErr == nil {
				_, _, detailsRows, decErr := decodeAndRenderAvatar(data)
				if decErr == nil {
					avRows = detailsRows
				}
			}
		}
		return userProfileLoadedMsg{profile: p, avatarRows: avRows}
	}
}

func (m *AppModel) openInvitesModal() tea.Cmd {
	m.modal = ModalInvites
	m.modalIdx = 0
	if m.svc == nil {
		return nil
	}
	return func() tea.Msg {
		invites, err := m.svc.ListInvites(m.ctx)
		return invitesLoadedMsg{invites: invites, err: err}
	}
}

func (m *AppModel) filteredContacts() []backend.Contact {
	q := strings.ToLower(strings.TrimSpace(m.searchInput.Value()))
	if q == "" {
		return m.contacts
	}
	var out []backend.Contact
	for _, c := range m.contacts {
		if strings.Contains(strings.ToLower(c.Name), q) || strings.Contains(strings.ToLower(c.MID), q) {
			out = append(out, c)
		}
	}
	return out
}

type msgSearchMatch struct {
	Idx int
	Msg backend.Message
}

func (m *AppModel) filteredMsgMatches() []msgSearchMatch {
	msgs := m.messages[m.activeChatID]
	q := strings.ToLower(strings.TrimSpace(m.searchInput.Value()))
	var out []msgSearchMatch
	for i := len(msgs) - 1; i >= 0; i-- {
		msg := msgs[i]
		if q == "" || strings.Contains(strings.ToLower(msg.Text), q) || strings.Contains(strings.ToLower(msg.SenderName), q) {
			out = append(out, msgSearchMatch{Idx: i, Msg: msg})
			if len(out) >= 50 {
				break
			}
		}
	}
	return out
}

func (m *AppModel) markChatReadCmd(chatID string) tea.Cmd {
	if chatID == "" || m.svc == nil {
		return nil
	}
	for i := range m.chats {
		if m.chats[i].ID == chatID {
			m.chats[i].UnreadCount = 0
			m.chats[i].UnreadKnown = true
			break
		}
	}
	return func() tea.Msg {
		err := m.svc.MarkRead(m.ctx, chatID, "")
		return actionResultMsg{label: "Marked as read", err: err}
	}
}

func (m *AppModel) jumpToMessageID(id string) tea.Cmd {
	if id == "" || m.activeChatID == "" {
		return nil
	}
	msgs := m.messages[m.activeChatID]
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].ID == id {
			m.msgFocusIdx = i
			m.ensureFocusVisible = true
			return m.requestVisibleThumbnailsCmd()
		}
	}
	return m.showToast("Referenced message not in loaded history", false)
}

func (m *AppModel) openFileSendModal() {
	m.modal = ModalFileSend
	m.fileInput.SetValue("")
	m.fileInput.Focus()
}

func (m *AppModel) openStickerPickerModal() tea.Cmd {
	m.modal = ModalStickerPicker
	m.modalIdx = 0
	m.stickerPickerFirstRow = 0
	return m.requestStickerPickerThumbnailsCmd()
}

func (m *AppModel) availableStickers() []stickerPreset {
	list := make([]stickerPreset, 0, len(defaultStickers)+8)
	seen := make(map[string]bool)
	for _, s := range defaultStickers {
		seen[s.PackageID+"/"+s.StickerID] = true
		list = append(list, s)
	}
	for _, msg := range m.messages[m.activeChatID] {
		if msg.Kind == "sticker" && msg.StickerPackageID != "" && msg.StickerID != "" {
			key := msg.StickerPackageID + "/" + msg.StickerID
			if !seen[key] {
				seen[key] = true
				list = append(list, stickerPreset{
					Label:     "Chat sticker (" + key + ")",
					PackageID: msg.StickerPackageID,
					StickerID: msg.StickerID,
				})
				if len(list) >= 16 {
					break
				}
			}
		}
	}
	return list
}

func (m *AppModel) sendStickerCmd(pkgID, stkID string) tea.Cmd {
	if m.activeChatID == "" || pkgID == "" || stkID == "" {
		return nil
	}
	chatID := m.activeChatID
	replyTo := ""
	if m.replyTarget != nil {
		replyTo = m.replyTarget.ID
	}
	m.replyTarget = nil

	m.tempSeq++
	tempID := fmt.Sprintf("pending-%d", m.tempSeq)
	m.mergeMessage(chatID, backend.Message{
		ID:               tempID,
		ChatID:           chatID,
		SenderName:       "You",
		IsOutgoing:       true,
		SentAt:           time.Now(),
		Kind:             "sticker",
		Text:             "[Sticker]",
		StickerPackageID: pkgID,
		StickerID:        stkID,
		ReplyToID:        replyTo,
		SendState:        backend.SendPending,
	})
	m.msgFocusIdx = len(m.messages[chatID]) - 1
	m.msgScroll = 0

	return tea.Batch(
		func() tea.Msg {
			sent, err := m.svc.SendSticker(m.ctx, chatID, pkgID, stkID, replyTo)
			return sendResultMsg{chatID: chatID, tempID: tempID, msg: sent, err: err}
		},
		m.requestVisibleThumbnailsCmd(),
	)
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

type messageActionItem struct {
	key   string
	label string
}

func messageActionItems(sel *backend.Message) []messageActionItem {
	items := []messageActionItem{
		{key: "r", label: "r  Reply"},
		{key: "a", label: "a  React"},
		{key: "y", label: "y  Copy text"},
		{key: "v", label: "v  Download attachment"},
		{key: "D", label: "D  Unsend (own message)"},
		{key: "u", label: "u  User info"},
	}
	if sel != nil {
		if sel.Kind == "image" {
			items = append(items, messageActionItem{key: "o", label: "o  View image"})
		}
		if sel.ReplyToID != "" {
			items = append(items, messageActionItem{key: "g", label: "g  Go to referenced message"})
		}
	}
	return items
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
		actions := messageActionItems(sel)
		actionCount := len(actions)
		switch ks {
		case "j", "down":
			m.modalIdx = (m.modalIdx + 1) % actionCount
		case "k", "up":
			m.modalIdx = (m.modalIdx + actionCount - 1) % actionCount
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
		case "o":
			if sel.Kind == "image" {
				return m, m.openImageViewer(m.activeChatID, sel.ID)
			}
		case "u":
			if sel.SenderMID != "" {
				return m, m.openUserProfileModal(sel.SenderMID)
			}
		case "g":
			if sel.ReplyToID != "" {
				m.modal = ModalNone
				return m, m.jumpToMessageID(sel.ReplyToID)
			}
		case "enter":
			if m.modalIdx >= 0 && m.modalIdx < len(actions) {
				k := actions[m.modalIdx].key
				return m.handleModalKey(tea.KeyPressMsg{Code: rune(k[0]), Text: k})
			}
		}
		return m, nil

	case ModalImageViewer:
		switch ks {
		case "esc", "q":
			m.modal = ModalNone
			return m, nil
		case "left", "h":
			return m, m.stepImageViewer(-1)
		case "right", "l":
			return m, m.stepImageViewer(1)
		case "v":
			chatID, msgID := m.viewerChatID, m.viewerMsgID
			if chatID != "" && msgID != "" && m.svc != nil {
				return m, func() tea.Msg {
					p, err := m.svc.DownloadFile(m.ctx, chatID, msgID, "")
					return downloadResultMsg{path: p, err: err}
				}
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

	case ModalStickerPicker:
		stickers := m.availableStickers()
		if len(stickers) == 0 || ks == "esc" || ks == "q" {
			m.modal = ModalNone
			return m, nil
		}
		_, _, columns, rows := stickerGridGeometry(m.width, m.height)
		switch ks {
		case "left", "h":
			m.moveStickerSelection(-1, len(stickers), columns, rows)
		case "right", "l":
			m.moveStickerSelection(1, len(stickers), columns, rows)
		case "down", "j":
			m.moveStickerSelection(columns, len(stickers), columns, rows)
		case "up", "k":
			m.moveStickerSelection(-columns, len(stickers), columns, rows)
		case "enter":
			chosen := stickers[m.modalIdx]
			m.modal = ModalNone
			return m, m.sendStickerCmd(chosen.PackageID, chosen.StickerID)
		}
		return m, nil

	case ModalChatActions:
		chats := m.visibleChats()
		if m.chatFocusIdx < 0 || m.chatFocusIdx >= len(chats) || ks == "esc" || ks == "q" {
			m.modal = ModalNone
			return m, nil
		}
		target := chats[m.chatFocusIdx]
		switch ks {
		case "j", "down":
			m.modalIdx = (m.modalIdx + 1) % 3
		case "k", "up":
			m.modalIdx = (m.modalIdx + 2) % 3
		case "o":
			m.modal = ModalNone
			cmd := m.openFocusedChat()
			if layoutMode(m.width, m.height) == LayoutNarrow {
				m.setFocus(FocusConversation)
			}
			return m, cmd
		case "K":
			m.modal = ModalNone
			m.activeChatID = target.ID
			m.detailsOpen = true
			m.detailsScroll = 0
			return m, m.loadDetailsCmd(target.ID)
		case "r":
			m.modal = ModalNone
			return m, m.markChatReadCmd(target.ID)
		case "enter":
			switch m.modalIdx {
			case 0:
				return m.handleModalKey(tea.KeyPressMsg{Code: 'o', Text: "o"})
			case 1:
				return m.handleModalKey(tea.KeyPressMsg{Code: 'K', Text: "K"})
			case 2:
				return m.handleModalKey(tea.KeyPressMsg{Code: 'r', Text: "r"})
			}
		}
		return m, nil

	case ModalContacts:
		contacts := m.filteredContacts()
		switch ks {
		case "esc":
			m.searchInput.Blur()
			m.modal = ModalNone
			return m, nil
		case "down", "ctrl+n":
			if len(contacts) > 0 {
				m.modalIdx = (m.modalIdx + 1) % len(contacts)
			}
			return m, nil
		case "up", "ctrl+p":
			if len(contacts) > 0 {
				m.modalIdx = (m.modalIdx + len(contacts) - 1) % len(contacts)
			}
			return m, nil
		case "enter":
			if m.modalIdx >= 0 && m.modalIdx < len(contacts) {
				c := contacts[m.modalIdx]
				m.searchInput.Blur()
				m.modal = ModalNone
				foundIdx := -1
				for i, existing := range m.chats {
					if existing.ID == c.MID {
						foundIdx = i
						break
					}
				}
				if foundIdx < 0 {
					m.chats = append([]backend.Chat{{
						ID:            c.MID,
						Kind:          backend.ChatDirect,
						Title:         c.Name,
						AccentColorID: backend.AccentIDForMID(c.MID),
					}}, m.chats...)
					m.chatFilter = ""
					m.chatUnreadOnly = false
					m.chatFocusIdx = 0
				} else {
					m.chatFilter = ""
					m.chatUnreadOnly = false
					m.chatFocusIdx = foundIdx
				}
				return m, m.openFocusedChat()
			}
			m.searchInput.Blur()
			m.modal = ModalNone
			return m, nil
		default:
			var cmd tea.Cmd
			m.searchInput, cmd = m.searchInput.Update(msg)
			m.modalIdx = 0
			return m, cmd
		}

	case ModalInvites:
		if len(m.invites) == 0 || ks == "esc" || ks == "q" {
			m.modal = ModalNone
			return m, nil
		}
		if m.modalIdx >= len(m.invites) {
			m.modalIdx = len(m.invites) - 1
		}
		inv := m.invites[m.modalIdx]
		switch ks {
		case "j", "down":
			m.modalIdx = (m.modalIdx + 1) % len(m.invites)
		case "k", "up":
			m.modalIdx = (m.modalIdx + len(m.invites) - 1) % len(m.invites)
		case "a", "enter":
			m.modal = ModalNone
			return m, func() tea.Msg {
				err := m.svc.AcceptInvite(m.ctx, inv.ChatID)
				if err != nil {
					return actionResultMsg{err: err}
				}
				return invitesLoadedMsg{invites: nil}
			}
		case "x", "d":
			m.modal = ModalNone
			return m, func() tea.Msg {
				err := m.svc.RejectInvite(m.ctx, inv.ChatID)
				if err != nil {
					return actionResultMsg{err: err}
				}
				return invitesLoadedMsg{invites: nil}
			}
		}
		return m, nil

	case ModalMsgSearch:
		matches := m.filteredMsgMatches()
		switch ks {
		case "esc":
			m.searchInput.Blur()
			m.modal = ModalNone
			return m, nil
		case "down", "ctrl+n":
			if len(matches) > 0 {
				m.modalIdx = (m.modalIdx + 1) % len(matches)
			}
			return m, nil
		case "up", "ctrl+p":
			if len(matches) > 0 {
				m.modalIdx = (m.modalIdx + len(matches) - 1) % len(matches)
			}
			return m, nil
		case "enter":
			m.searchInput.Blur()
			m.modal = ModalNone
			if m.modalIdx >= 0 && m.modalIdx < len(matches) {
				m.msgFocusIdx = matches[m.modalIdx].Idx
				m.ensureFocusVisible = true
				return m, m.requestVisibleThumbnailsCmd()
			}
			return m, nil
		default:
			var cmd tea.Cmd
			m.searchInput, cmd = m.searchInput.Update(msg)
			m.modalIdx = 0
			return m, cmd
		}

	case ModalUserProfile:
		switch ks {
		case "esc", "q":
			m.modal = ModalNone
			return m, nil
		case "enter", "c":
			if m.userProfile != nil && !m.userProfile.IsSelf && m.userProfile.MID != "" {
				p := m.userProfile
				m.modal = ModalNone
				foundIdx := -1
				for i, existing := range m.chats {
					if existing.ID == p.MID {
						foundIdx = i
						break
					}
				}
				if foundIdx < 0 {
					m.chats = append([]backend.Chat{{
						ID:            p.MID,
						Kind:          backend.ChatDirect,
						Title:         p.DisplayName,
						AvatarPath:    p.AvatarPath,
						AccentColorID: backend.AccentIDForMID(p.MID),
					}}, m.chats...)
					m.chatFilter = ""
					m.chatUnreadOnly = false
					m.chatFocusIdx = 0
				} else {
					m.chatFilter = ""
					m.chatUnreadOnly = false
					m.chatFocusIdx = foundIdx
				}
				return m, m.openFocusedChat()
			}
			m.modal = ModalNone
			return m, nil
		}
		return m, nil
	}
	return m, nil
}

const (
	maxThumbCacheEntries     = 96
	maxConcurrentThumbFetch  = 4
	maxConcurrentThumbDecode = 2
)

func thumbKey(chatID, msgID string) string {
	return chatID + "\x00" + msgID
}

func (m *AppModel) ensureThumbCache() {
	if m.thumbCache == nil {
		m.thumbCache = make(map[string]*thumbEntry)
	}
	if m.thumbLRU == nil {
		m.thumbLRU = list.New()
	}
}

func (m *AppModel) touchThumbEntry(entry *thumbEntry) {
	if entry == nil || entry.lruElem == nil || m.thumbLRU == nil {
		return
	}
	if m.thumbLRU.Front() != entry.lruElem {
		m.thumbLRU.MoveToFront(entry.lruElem)
	}
}

func (m *AppModel) getOrCreateThumbEntry(key string) *thumbEntry {
	m.ensureThumbCache()
	if entry := m.thumbCache[key]; entry != nil {
		m.touchThumbEntry(entry)
		return entry
	}
	entry := &thumbEntry{key: key}
	entry.lruElem = m.thumbLRU.PushFront(entry)
	m.thumbCache[key] = entry
	for m.thumbLRU.Len() > maxThumbCacheEntries {
		back := m.thumbLRU.Back()
		if back == nil {
			break
		}
		evict := back.Value.(*thumbEntry)
		if evict == entry {
			break
		}
		m.thumbLRU.Remove(back)
		delete(m.thumbCache, evict.key)
	}
	return entry
}

func (m *AppModel) getThumbEntry(chatID, msgID string) *thumbEntry {
	if m.thumbCache == nil {
		return nil
	}
	entry := m.thumbCache[thumbKey(chatID, msgID)]
	if entry != nil {
		m.touchThumbEntry(entry)
	}
	return entry
}

func (m *AppModel) allocKittyID() uint32 {
	id := m.nextKittyID
	if id == 0 {
		id = 1
	}
	m.nextKittyID = id + 1
	if m.nextKittyID == 0 {
		m.nextKittyID = 1
	}
	return id
}

type avatarEntry struct {
	path        string
	status      thumbStatus
	listRows    []string
	msgRows     []string
	detailsRows []string
}

func (m *AppModel) storeAvatarResult(msg avatarLoadedMsg) {
	if m.avatarCache == nil {
		m.avatarCache = make(map[string]*avatarEntry)
	}
	if msg.err != nil {
		m.avatarCache[msg.chatID] = &avatarEntry{path: msg.avatarPath, status: thumbFailed}
		return
	}
	m.avatarCache[msg.chatID] = &avatarEntry{
		path:        msg.avatarPath,
		status:      thumbReady,
		listRows:    msg.listRows,
		msgRows:     msg.msgRows,
		detailsRows: msg.detailsRows,
	}
}

func (m *AppModel) requestVisibleAvatarsCmd() tea.Cmd {
	if m.svc == nil {
		return nil
	}
	chats := m.visibleChats()
	if len(chats) == 0 {
		return nil
	}
	layout := ComputeLayout(m.width, m.height, m.detailsOpen, m.focus)
	capacity := 12
	if !layout.Chats.Empty() {
		capacity = max(1, (layout.Chats.Dy()-2)/4)
	}
	start := 0
	if m.chatFocusIdx >= capacity {
		start = m.chatFocusIdx - capacity + 1
	}
	end := min(len(chats), start+capacity)
	if m.avatarCache == nil {
		m.avatarCache = make(map[string]*avatarEntry)
	}
	var cmds []tea.Cmd
	fetchSem := m.thumbFetchSem
	for i := start; i < end; i++ {
		c := chats[i]
		if c.AvatarPath == "" {
			continue
		}
		if cur := m.avatarCache[c.ID]; cur != nil && cur.path == c.AvatarPath && cur.status != thumbMissing {
			continue
		}
		m.avatarCache[c.ID] = &avatarEntry{path: c.AvatarPath, status: thumbLoading}
		chatID := c.ID
		avatarPath := c.AvatarPath
		cmds = append(cmds, func() tea.Msg {
			if fetchSem != nil {
				select {
				case fetchSem <- struct{}{}:
				case <-m.ctx.Done():
					return avatarLoadedMsg{chatID: chatID, avatarPath: avatarPath, err: m.ctx.Err()}
				}
			}
			data, err := m.svc.DownloadAvatar(m.ctx, avatarPath)
			if fetchSem != nil {
				<-fetchSem
			}
			if err != nil {
				return avatarLoadedMsg{chatID: chatID, avatarPath: avatarPath, err: err}
			}
			listRows, msgRows, detailsRows, err := decodeAndRenderAvatar(data)
			return avatarLoadedMsg{
				chatID:      chatID,
				avatarPath:  avatarPath,
				listRows:    listRows,
				msgRows:     msgRows,
				detailsRows: detailsRows,
				err:         err,
			}
		})
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

func (m *AppModel) storeThumbResult(msg thumbLoadedMsg) {
	entry := m.getOrCreateThumbEntry(thumbKey(msg.chatID, msg.msgID))
	if msg.err != nil {
		entry.status = thumbFailed
	} else {
		entry.status = thumbReady
		entry.single = msg.single
		entry.album = msg.album
		entry.srcW = msg.srcW
		entry.srcH = msg.srcH
	}
}

func (m *AppModel) storeViewerResult(msg viewerLoadedMsg) {
	entry := m.getOrCreateThumbEntry(thumbKey(msg.chatID, msg.msgID))
	entry.viewerProto = msg.proto
	entry.viewerMaxW = msg.maxW
	entry.viewerMaxH = msg.maxH
	if msg.err != nil {
		entry.viewerStatus = thumbFailed
		return
	}
	entry.viewerStatus = thumbReady
	entry.viewer = msg.block
	if msg.srcW > 0 {
		entry.srcW = msg.srcW
	}
	if msg.srcH > 0 {
		entry.srcH = msg.srcH
	}
}

func (m *AppModel) viewerImageBounds() (int, int) {
	if m.width <= 0 || m.height <= 0 {
		return 0, 0
	}
	w := min(m.width-4, max(36, m.width*85/100))
	h := min(m.height-4, max(16, m.height*85/100))
	return max(1, w-4), max(1, h-4)
}

func (m *AppModel) conversationImageIndices(chatID string) []int {
	msgs := m.messages[chatID]
	var out []int
	for i, msg := range msgs {
		if msg.Kind == "image" && msg.ID != "" {
			out = append(out, i)
		}
	}
	return out
}

func (m *AppModel) openImageViewer(chatID, msgID string) tea.Cmd {
	if chatID == "" || msgID == "" {
		return nil
	}
	m.modal = ModalImageViewer
	m.viewerChatID = chatID
	m.viewerMsgID = msgID
	return m.requestViewerImageCmd(chatID, msgID)
}

func (m *AppModel) stepImageViewer(delta int) tea.Cmd {
	indices := m.conversationImageIndices(m.viewerChatID)
	if len(indices) == 0 {
		return nil
	}
	curPos := -1
	msgs := m.messages[m.viewerChatID]
	for pos, msgIdx := range indices {
		if msgs[msgIdx].ID == m.viewerMsgID {
			curPos = pos
			break
		}
	}
	if curPos < 0 {
		curPos = 0
	}
	nextPos := max(0, min(len(indices)-1, curPos+delta))
	if nextPos == curPos {
		return nil
	}
	nextMsgIdx := indices[nextPos]
	m.msgFocusIdx = nextMsgIdx
	m.ensureFocusVisible = true
	m.viewerMsgID = msgs[nextMsgIdx].ID
	return m.requestViewerImageCmd(m.viewerChatID, m.viewerMsgID)
}

func (m *AppModel) requestViewerImageCmd(chatID, msgID string) tea.Cmd {
	if m.svc == nil || chatID == "" || msgID == "" {
		return nil
	}
	maxW, maxH := m.viewerImageBounds()
	if maxW <= 0 || maxH <= 0 {
		return nil
	}
	proto := m.imageProtocol
	quality := m.imageQuality
	entry := m.getOrCreateThumbEntry(thumbKey(chatID, msgID))
	if entry.viewerStatus == thumbReady && entry.viewerProto == proto && entry.viewerMaxW == maxW && entry.viewerMaxH == maxH {
		return nil
	}
	if entry.viewerStatus == thumbLoading && entry.viewerProto == proto && entry.viewerMaxW == maxW && entry.viewerMaxH == maxH {
		return nil
	}
	entry.viewerStatus = thumbLoading
	entry.viewerProto = proto
	entry.viewerMaxW = maxW
	entry.viewerMaxH = maxH

	var imageID uint32
	if proto == ProtoKitty {
		imageID = m.allocKittyID()
	}
	fetchSem := m.thumbFetchSem
	decodeSem := m.thumbDecodeSem
	return func() tea.Msg {
		if fetchSem != nil {
			select {
			case fetchSem <- struct{}{}:
			case <-m.ctx.Done():
				return viewerLoadedMsg{chatID: chatID, msgID: msgID, proto: proto, maxW: maxW, maxH: maxH, err: m.ctx.Err()}
			}
		}
		data, err := m.svc.DownloadThumbnail(m.ctx, chatID, msgID)
		if fetchSem != nil {
			<-fetchSem
		}
		if err != nil {
			return viewerLoadedMsg{chatID: chatID, msgID: msgID, proto: proto, maxW: maxW, maxH: maxH, err: err}
		}
		if decodeSem != nil {
			select {
			case decodeSem <- struct{}{}:
			case <-m.ctx.Done():
				return viewerLoadedMsg{chatID: chatID, msgID: msgID, proto: proto, maxW: maxW, maxH: maxH, err: m.ctx.Err()}
			}
			defer func() { <-decodeSem }()
		}
		block, sw, sh, err := decodeAndRenderViewerImage(data, proto, quality, maxW, maxH, imageID)
		return viewerLoadedMsg{
			chatID: chatID,
			msgID:  msgID,
			proto:  proto,
			maxW:   maxW,
			maxH:   maxH,
			block:  block,
			srcW:   sw,
			srcH:   sh,
			err:    err,
		}
	}
}

func (m *AppModel) requestVisibleThumbnailsCmd() tea.Cmd {
	if m.svc == nil || m.activeChatID == "" || m.width <= 0 || m.height <= 0 {
		return nil
	}
	chatID := m.activeChatID
	msgs := m.messages[chatID]
	if len(msgs) == 0 {
		return nil
	}
	layout := ComputeLayout(m.width, m.height, m.detailsOpen, m.focus)
	if layout.Conversation.Empty() {
		return nil
	}
	inner := layout.Conversation.Inset(1)
	if inner.Empty() {
		return nil
	}
	compH := 3
	if m.replyTarget != nil && m.replyTarget.ChatID == chatID {
		compH = 4
	}
	compH = min(compH, max(1, inner.Dy()-2))
	histH := max(0, inner.Dy()-compH)
	if m.historyErr[chatID] != "" {
		histH = max(0, histH-1)
	}
	if histH <= 0 {
		return nil
	}

	indices := m.visibleImageIndices(chatID, msgs, inner.Dx(), histH)
	if len(indices) == 0 {
		return nil
	}

	var cmds []tea.Cmd
	proto := m.imageProtocol
	quality := m.imageQuality
	fetchSem := m.thumbFetchSem
	decodeSem := m.thumbDecodeSem
	for _, idx := range indices {
		msg := msgs[idx]
		if msg.ID == "" {
			continue
		}
		key := thumbKey(chatID, msg.ID)
		if existing := m.thumbCache[key]; existing != nil && existing.status != thumbMissing {
			m.touchThumbEntry(existing)
			continue
		}
		entry := m.getOrCreateThumbEntry(key)
		entry.status = thumbLoading

		msgID := msg.ID
		msgKind := msg.Kind
		stkPkgID := msg.StickerPackageID
		stkID := msg.StickerID
		var singleID, albumID uint32
		if proto == ProtoKitty {
			singleID = m.allocKittyID()
			albumID = m.allocKittyID()
		}
		cmds = append(cmds, func() tea.Msg {
			if fetchSem != nil {
				select {
				case fetchSem <- struct{}{}:
				case <-m.ctx.Done():
					return thumbLoadedMsg{chatID: chatID, msgID: msgID, err: m.ctx.Err()}
				}
			}
			var data []byte
			var err error
			if msgKind == "sticker" && stkID != "" {
				data, err = m.svc.DownloadSticker(m.ctx, stkPkgID, stkID)
			} else {
				data, err = m.svc.DownloadThumbnail(m.ctx, chatID, msgID)
			}
			if fetchSem != nil {
				<-fetchSem
			}
			if err != nil {
				return thumbLoadedMsg{chatID: chatID, msgID: msgID, err: err}
			}
			if decodeSem != nil {
				select {
				case decodeSem <- struct{}{}:
				case <-m.ctx.Done():
					return thumbLoadedMsg{chatID: chatID, msgID: msgID, err: m.ctx.Err()}
				}
				defer func() { <-decodeSem }()
			}
			single, album, sw, sh, err := decodeAndRenderThumbnails(data, proto, quality, singleID, albumID)
			return thumbLoadedMsg{
				chatID: chatID,
				msgID:  msgID,
				single: single,
				album:  album,
				srcW:   sw,
				srcH:   sh,
				err:    err,
			}
		})
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

type stickerThumbEntry struct {
	status thumbStatus
	proto  ImageProtocol
	block  thumbBlock
}

func stickerCacheKey(pkgID, stkID string) string {
	return pkgID + "/" + stkID
}

func (m *AppModel) storeStickerThumbResult(msg stickerThumbLoadedMsg) {
	if m.stickerThumbCache == nil {
		m.stickerThumbCache = make(map[string]*stickerThumbEntry)
	}
	if msg.err != nil {
		m.stickerThumbCache[msg.key] = &stickerThumbEntry{status: thumbFailed, proto: msg.proto}
		return
	}
	m.stickerThumbCache[msg.key] = &stickerThumbEntry{
		status: thumbReady,
		proto:  msg.proto,
		block:  msg.block,
	}
}

func (m *AppModel) transferThumbEntry(chatID, fromMsgID, toMsgID string) {
	if chatID == "" || fromMsgID == "" || toMsgID == "" || fromMsgID == toMsgID {
		return
	}
	src := m.getThumbEntry(chatID, fromMsgID)
	if src == nil || src.status == thumbMissing {
		return
	}
	dst := m.getOrCreateThumbEntry(thumbKey(chatID, toMsgID))
	dst.status = src.status
	dst.single = src.single
	dst.album = src.album
	dst.srcW = src.srcW
	dst.srcH = src.srcH
}

func (m *AppModel) requestStickerPickerThumbnailsCmd() tea.Cmd {
	if m.svc == nil {
		return nil
	}
	stickers := m.availableStickers()
	if len(stickers) == 0 {
		return nil
	}
	if m.stickerThumbCache == nil {
		m.stickerThumbCache = make(map[string]*stickerThumbEntry)
	}
	proto := m.imageProtocol
	quality := m.imageQuality
	fetchSem := m.thumbFetchSem
	decodeSem := m.thumbDecodeSem
	var cmds []tea.Cmd
	for _, s := range stickers {
		if s.StickerID == "" {
			continue
		}
		key := stickerCacheKey(s.PackageID, s.StickerID)
		if cur := m.stickerThumbCache[key]; cur != nil && cur.proto == proto && (cur.status == thumbReady || cur.status == thumbLoading) {
			continue
		}
		m.stickerThumbCache[key] = &stickerThumbEntry{status: thumbLoading, proto: proto}
		pkgID := s.PackageID
		stkID := s.StickerID
		var imageID uint32
		if proto == ProtoKitty {
			imageID = m.allocKittyID()
		}
		cmds = append(cmds, func() tea.Msg {
			if fetchSem != nil {
				select {
				case fetchSem <- struct{}{}:
				case <-m.ctx.Done():
					return stickerThumbLoadedMsg{key: key, proto: proto, err: m.ctx.Err()}
				}
			}
			data, err := m.svc.DownloadSticker(m.ctx, pkgID, stkID)
			if fetchSem != nil {
				<-fetchSem
			}
			if err != nil {
				return stickerThumbLoadedMsg{key: key, proto: proto, err: err}
			}
			if decodeSem != nil {
				select {
				case decodeSem <- struct{}{}:
				case <-m.ctx.Done():
					return stickerThumbLoadedMsg{key: key, proto: proto, err: m.ctx.Err()}
				}
				defer func() { <-decodeSem }()
			}
			block, err := decodeAndRenderStickerTile(data, proto, quality, stickerTileWidth-2, stickerTileHeight-1, imageID)
			return stickerThumbLoadedMsg{key: key, proto: proto, block: block, err: err}
		})
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

func (m *AppModel) moveStickerSelection(delta, count, columns, rows int) {
	if count <= 0 {
		m.modalIdx = 0
		m.stickerPickerFirstRow = 0
		return
	}
	m.modalIdx = max(0, min(count-1, m.modalIdx+delta))
	m.keepStickerSelectionVisible(count, columns, rows)
}

func (m *AppModel) keepStickerSelectionVisible(count, columns, rows int) {
	if count <= 0 {
		m.stickerPickerFirstRow = 0
		return
	}
	columns = max(1, columns)
	rows = max(1, rows)
	m.modalIdx = max(0, min(count-1, m.modalIdx))
	selectedRow := m.modalIdx / columns
	if selectedRow < m.stickerPickerFirstRow {
		m.stickerPickerFirstRow = selectedRow
	}
	if selectedRow >= m.stickerPickerFirstRow+rows {
		m.stickerPickerFirstRow = selectedRow - rows + 1
	}
	maxRow := (count - 1) / columns
	m.stickerPickerFirstRow = max(0, min(m.stickerPickerFirstRow, max(0, maxRow-rows+1)))
}

func (m *AppModel) handleStickerPickerMouseClick(pt image.Point, recordClick func(string) bool) (tea.Model, tea.Cmd) {
	modalW, modalH, columns, rows := stickerGridGeometry(m.width, m.height)
	x := max(0, (m.width-modalW)/2)
	y := max(0, (m.height-modalH)/2)
	frame := image.Rect(x, y, x+modalW, y+modalH)
	if !pt.In(frame) {
		return m, nil
	}
	if pt.Y == frame.Min.Y && pt.X == frame.Max.X-3 {
		m.modal = ModalNone
		return m, nil
	}
	stickers := m.availableStickers()
	if len(stickers) == 0 {
		return m, nil
	}
	m.keepStickerSelectionVisible(len(stickers), columns, rows)
	inner := frame.Inset(1)
	gridH := min(rows*stickerTileHeight, max(0, inner.Dy()-1))
	gridRect := image.Rect(inner.Min.X, inner.Min.Y, min(inner.Max.X, inner.Min.X+columns*stickerTileWidth), inner.Min.Y+gridH)
	if !pt.In(gridRect) {
		return m, nil
	}
	col := (pt.X - gridRect.Min.X) / stickerTileWidth
	row := (pt.Y - gridRect.Min.Y) / stickerTileHeight
	idx := (m.stickerPickerFirstRow+row)*columns + col
	if idx < 0 || idx >= len(stickers) {
		return m, nil
	}
	m.modalIdx = idx
	chosen := stickers[idx]
	if recordClick("sticker:" + stickerCacheKey(chosen.PackageID, chosen.StickerID)) {
		m.modal = ModalNone
		return m, m.sendStickerCmd(chosen.PackageID, chosen.StickerID)
	}
	return m, nil
}
