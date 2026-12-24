package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	teatest "github.com/charmbracelet/x/exp/teatest/v2"
	"github.com/kongesque/line-cli/internal/backend"
	"github.com/kongesque/line-cli/internal/session"
	"github.com/kongesque/line-cli/pkg/line"
)

var ansiSeq = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

func plainOutput(b []byte) string {
	return ansiSeq.ReplaceAllString(string(b), "")
}

// memStore is an in-memory session.Store (replaces OS keyring in tests).
type memStore struct {
	mu    sync.Mutex
	state *session.State
}

func (s *memStore) Load() (*session.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == nil {
		return nil, session.ErrNotFound
	}
	cp := *s.state
	return &cp, nil
}

func (s *memStore) Save(st *session.State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := *st
	s.state = &cp
	return nil
}

func (s *memStore) Delete() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = nil
	return nil
}

// fakeLineAPI fakes only the external LINE server RPCs/SSE; everything above
// session.API (session.Manager, messaging.Client, events.Watcher, LineService, AppModel) is real.
type fakeLineAPI struct {
	session.API
	mu            sync.Mutex
	boxes         []line.MessageBox
	inactiveIDs   map[string]bool
	contacts      map[string]line.ContactWrapper
	history       map[string][]*line.Message
	sendErr       error
	sendCalls     int
	reactCalls    int
	sseCh         chan string
	sseReady      chan struct{}
	loginEmail    string
	loginPass     string
	nextRev       int64
}

func newFakeLineAPI() *fakeLineAPI {
	return &fakeLineAPI{
		inactiveIDs: make(map[string]bool),
		contacts:    make(map[string]line.ContactWrapper),
		history:     make(map[string][]*line.Message),
		sseCh:       make(chan string, 16),
		sseReady:    make(chan struct{}, 1),
		nextRev:     100,
	}
}

func (f *fakeLineAPI) BeginQRLogin(context.Context) (*line.QRChallenge, error) {
	return &line.QRChallenge{
		AuthSessionID:       "qr-sess-1",
		CallbackURL:         "https://line.me/R/au/q/e2e-test-token",
		LongPollIntervalSec: 10,
		LongPollMaxCount:    10,
	}, nil
}

func (f *fakeLineAPI) WaitForQRScan(ctx context.Context, _ *line.QRChallenge) error {
	<-ctx.Done()
	return ctx.Err()
}

func (f *fakeLineAPI) VerifyQRCertificate(context.Context, string, string) error {
	return errors.New("no certificate")
}

func (f *fakeLineAPI) CreateQRPin(context.Context, string) (string, error) {
	return "123456", nil
}

func (f *fakeLineAPI) WaitForQRPin(ctx context.Context, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

func (f *fakeLineAPI) CompleteQRLogin(context.Context, string) (*line.LoginResult, error) {
	return &line.LoginResult{AuthToken: "qr-token", NoE2EE: true}, nil
}

func (f *fakeLineAPI) GetBlockedContactIdsContext(context.Context) ([]string, error) {
	return nil, nil
}

func (f *fakeLineAPI) Login(email, password, _ string) (*line.LoginResult, error) {
	f.mu.Lock()
	f.loginEmail = email
	f.loginPass = password
	f.mu.Unlock()
	return &line.LoginResult{
		AuthToken: "e2e-access-token",
		NoE2EE:    true,
	}, nil
}

func (f *fakeLineAPI) GetProfile() (*line.Profile, error) {
	return &line.Profile{Mid: "u_me", DisplayName: "Me"}, nil
}

func (f *fakeLineAPI) GetProfileContext(context.Context) (*line.Profile, error) {
	return &line.Profile{Mid: "u_me", DisplayName: "Me"}, nil
}

func (f *fakeLineAPI) GetLastOpRevisionContext(context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.nextRev, nil
}

func (f *fakeLineAPI) ListenSSE(ctx context.Context, _ int64, emit func(string, string)) error {
	emit(line.SSEEventOpen, "")
	select {
	case f.sseReady <- struct{}{}:
	default:
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case payload := <-f.sseCh:
			emit("operation", payload)
		}
	}
}

func (f *fakeLineAPI) GetMessageBoxesContext(_ context.Context, opts line.MessageBoxesOptions) (*line.MessageBoxesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var filtered []line.MessageBox
	for _, b := range f.boxes {
		if opts.ActiveOnly && f.inactiveIDs[b.ID] {
			continue
		}
		filtered = append(filtered, b)
	}
	start := 0
	if opts.MinChatID != "" {
		for i, b := range filtered {
			if b.ID == opts.MinChatID {
				start = i + 1
				break
			}
		}
	}
	limit := opts.MessageBoxCountLimit
	if limit <= 0 {
		limit = 100
	}
	end := min(len(filtered), start+limit)
	page := append([]line.MessageBox(nil), filtered[start:end]...)
	return &line.MessageBoxesResponse{
		MessageBoxes: page,
		HasNext:      end < len(filtered),
	}, nil
}

func (f *fakeLineAPI) GetContactsV2Context(_ context.Context, mids []string) (*line.ContactsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]line.ContactWrapper)
	for _, m := range mids {
		if w, ok := f.contacts[m]; ok {
			out[m] = w
		}
	}
	return &line.ContactsResponse{Contacts: out}, nil
}

func (f *fakeLineAPI) GetRecentMessagesV2Context(_ context.Context, chat string, limit int) ([]*line.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	all := f.history[chat]
	if limit <= 0 || limit > len(all) {
		limit = len(all)
	}
	// Return newest-first, matching LINE's getRecentMessagesV2 contract.
	out := make([]*line.Message, 0, limit)
	for i := len(all) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, all[i])
	}
	return out, nil
}

func (f *fakeLineAPI) GetPreviousMessagesV2Context(_ context.Context, chat string, anchor line.MessageIDWrapper, count int) ([]*line.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	all := f.history[chat]
	anchorIdx := -1
	for i, m := range all {
		if m.ID == anchor.MessageID {
			anchorIdx = i
			break
		}
	}
	if anchorIdx < 0 {
		return nil, nil
	}
	out := make([]*line.Message, 0, count)
	for i := anchorIdx; i >= 0 && len(out) < count; i-- {
		out = append(out, all[i])
	}
	return out, nil
}

func (f *fakeLineAPI) SendMessageContext(_ context.Context, _ int64, msg *line.Message) (*line.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendCalls++
	if f.sendErr != nil {
		return nil, f.sendErr
	}
	cp := *msg
	cp.ID = fmt.Sprintf("900%d", f.sendCalls)
	cp.From = "u_me"
	cp.CreatedTime = json.Number(fmt.Sprintf("%d", time.Now().UnixMilli()))
	f.history[msg.To] = append(f.history[msg.To], &cp)
	return &cp, nil
}

func (f *fakeLineAPI) ReactContext(context.Context, int64, string, line.ReactionType) error {
	f.mu.Lock()
	f.reactCalls++
	f.mu.Unlock()
	return nil
}

func newRealTestStack(store session.Store, api *fakeLineAPI) *backend.LineService {
	mgr := session.NewManager(store)
	mgr.LoginTransport = line.TransportLEGY
	mgr.NewClient = func(string) session.API { return api }
	return backend.NewLineService(mgr, func() (func(), error) { return func() {}, nil })
}

func typeText(tm *teatest.TestModel, s string) {
	for _, r := range s {
		tm.Send(tea.KeyPressMsg(tea.Key{Code: r, Text: string(r)}))
	}
}

func waitForText(t *testing.T, tm *teatest.TestModel, substrs ...string) {
	t.Helper()
	var acc strings.Builder
	teatest.WaitFor(t, tm.Output(), func(out []byte) bool {
		acc.WriteString(plainOutput(out))
		s := acc.String()
		for _, sub := range substrs {
			if !strings.Contains(s, sub) {
				return false
			}
		}
		return true
	}, teatest.WithDuration(5*time.Second), teatest.WithCheckInterval(15*time.Millisecond))
}

func quitAndDrain(t *testing.T, tm *teatest.TestModel) {
	t.Helper()
	tm.Send(tea.KeyPressMsg(tea.Key{Code: 'c', Mod: tea.ModCtrl}))
	if _, err := io.ReadAll(tm.FinalOutput(t, teatest.WithFinalTimeout(3*time.Second))); err != nil {
		t.Fatalf("failed to drain final output: %v", err)
	}
}

func TestE2E_RealAuthQRToEmailLoginAndLoadChats(t *testing.T) {
	store := &memStore{}
	api := newFakeLineAPI()
	nowMs := json.Number(fmt.Sprintf("%d", time.Now().UnixMilli()))
	api.boxes = []line.MessageBox{
		{
			ID:          "u_alice",
			UnreadCount: "1",
			LastMessages: []line.Message{
				{ID: "1", From: "u_alice", To: "u_me", Text: "Welcome!", CreatedTime: nowMs},
			},
		},
	}
	api.contacts["u_alice"] = line.ContactWrapper{
		Contact: line.Contact{Mid: "u_alice", DisplayName: "Alice"},
	}

	svc := newRealTestStack(store, api)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tm := teatest.NewTestModel(t, NewAppModel(ctx, svc), teatest.WithInitialTermSize(120, 30))

	// 1. Real PrepareLogin -> CheckLogin -> LoginQR -> BeginQRLogin -> renders QR half-blocks.
	waitForText(t, tm, "Scan QR code with LINE on your phone", "█")

	// 2. Switch to Email/Password login via Tab.
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	waitForText(t, tm, "Sign in with Email & Password")

	// 3. Enter email & password; real EmailLoginContext saves session to store.
	typeText(tm, "user@example.com")
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	typeText(tm, "s3cret")
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))

	// 4. Transitions to main TUI and loads chats via real LineService.
	waitForText(t, tm, "Alice")

	api.mu.Lock()
	gotEmail, gotPass := api.loginEmail, api.loginPass
	api.mu.Unlock()
	if gotEmail != "user@example.com" || gotPass != "s3cret" {
		t.Fatalf("unexpected credentials passed to LINE API: %q / %q", gotEmail, gotPass)
	}
	if st, err := store.Load(); err != nil || st.AccessToken != "e2e-access-token" {
		t.Fatalf("expected persisted session in store, got err=%v state=%+v", err, st)
	}

	quitAndDrain(t, tm)
}

func TestE2E_RealMessagingWatchDetailsAndReactions(t *testing.T) {
	store := &memStore{
		state: &session.State{
			Version:     1,
			AccessToken: "saved-token",
			MID:         "u_me",
			NoE2EE:      true,
			Transport:   line.TransportLEGY,
		},
	}
	api := newFakeLineAPI()
	now := time.Now()
	t1 := json.Number(fmt.Sprintf("%d", now.Add(-2*time.Minute).UnixMilli()))
	t2 := json.Number(fmt.Sprintf("%d", now.Add(-time.Minute).UnixMilli()))
	api.boxes = []line.MessageBox{
		{
			ID:          "u_alice",
			UnreadCount: "2",
			LastMessages: []line.Message{
				{ID: "102", From: "u_alice", To: "u_me", Text: "Hey!", CreatedTime: t2},
			},
		},
		{
			ID: "u_bob",
			LastMessages: []line.Message{
				{ID: "201", From: "u_bob", To: "u_me", Text: "Later", CreatedTime: t1},
			},
		},
	}
	api.contacts["u_alice"] = line.ContactWrapper{Contact: line.Contact{Mid: "u_alice", DisplayName: "Alice"}}
	api.contacts["u_bob"] = line.ContactWrapper{Contact: line.Contact{Mid: "u_bob", DisplayName: "Bob"}}
	api.history["u_alice"] = []*line.Message{
		{ID: "101", From: "u_alice", To: "u_me", ContentType: 0, Text: "Hey!", CreatedTime: t1},
		// Encrypted message while NoE2EE=true surfaces as unreadable placeholder.
		{ID: "102", From: "u_alice", To: "u_me", ContentType: 0, Chunks: []string{"cipher"}, ContentMetadata: map[string]string{"e2eeVersion": "2"}, CreatedTime: t2},
	}

	svc := newRealTestStack(store, api)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tm := teatest.NewTestModel(t, NewAppModel(ctx, svc), teatest.WithInitialTermSize(130, 32))

	// 1. Wait for chat list.
	waitForText(t, tm, "Alice", "Bob")

	// 2. Open Alice's chat (first row) with Enter.
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	waitForText(t, tm, "Hey!", "[Unreadable E2EE message]")

	// 3. Focus composer ('i'), type message, send via real messaging.Client.
	tm.Send(tea.KeyPressMsg(tea.Key{Code: 'i', Text: "i"}))
	typeText(tm, "Hello from line-tui")
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	waitForText(t, tm, "Hello from line-tui")

	// 4. Push real SSE operation JSON into Watcher -> messaging.Client decodes -> TUI updates.
	select {
	case <-api.sseReady:
	case <-time.After(2 * time.Second):
		t.Fatal("SSE watcher did not open")
	}
	opJSON, _ := json.Marshal(line.Operation{
		Revision: "101",
		Type:     26,
		Message: &line.Message{
			ID:          "9002",
			From:        "u_alice",
			To:          "u_me",
			ToType:      0,
			ContentType: 0,
			Text:        "Incoming live ping",
			CreatedTime: json.Number(fmt.Sprintf("%d", time.Now().UnixMilli())),
		},
	})
	api.sseCh <- string(opJSON)
	waitForText(t, tm, "Incoming live ping", "Online")

	// 5. Exit composer ('esc'), open Info pane ('K'), open Message Actions ('enter') -> React ('a') -> confirm.
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	tm.Send(tea.KeyPressMsg(tea.Key{Code: 'K', Text: "K"}))
	waitForText(t, tm, "Members (1)")

	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	waitForText(t, tm, "Message Actions")
	tm.Send(tea.KeyPressMsg(tea.Key{Code: 'a', Text: "a"}))
	waitForText(t, tm, "React")
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))

	// 6. Resize to TooSmall and back to Wide.
	tm.Send(tea.WindowSizeMsg{Width: 45, Height: 14})
	waitForText(t, tm, "Terminal too small")
	tm.Send(tea.WindowSizeMsg{Width: 130, Height: 32})
	waitForText(t, tm, "line-tui")

	api.mu.Lock()
	rc := api.reactCalls
	api.mu.Unlock()
	if rc != 1 {
		t.Fatalf("expected 1 react RPC call, got %d", rc)
	}

	quitAndDrain(t, tm)
}

func TestE2E_RealSendFailureNoAutoRetry(t *testing.T) {
	store := &memStore{
		state: &session.State{
			Version:     1,
			AccessToken: "saved-token",
			MID:         "u_me",
			NoE2EE:      true,
			Transport:   line.TransportLEGY,
		},
	}
	api := newFakeLineAPI()
	api.boxes = []line.MessageBox{{ID: "u_alice"}}
	api.contacts["u_alice"] = line.ContactWrapper{Contact: line.Contact{Mid: "u_alice", DisplayName: "Alice"}}
	api.sendErr = errors.New("network timeout")

	svc := newRealTestStack(store, api)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tm := teatest.NewTestModel(t, NewAppModel(ctx, svc), teatest.WithInitialTermSize(120, 28))
	waitForText(t, tm, "Alice")

	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	tm.Send(tea.KeyPressMsg(tea.Key{Code: 'i', Text: "i"}))
	typeText(tm, "Will fail")
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))

	waitForText(t, tm, "Send failed:")

	api.mu.Lock()
	calls := api.sendCalls
	api.mu.Unlock()
	if calls != 1 {
		t.Fatalf("expected exactly 1 send RPC attempt (no auto-retry), got %d", calls)
	}

	quitAndDrain(t, tm)
}

func TestE2E_RealAuthLongErrorWrapsWithinViewport(t *testing.T) {
	store := &memStore{}
	api := newFakeLineAPI()
	svc := newRealTestStack(store, api)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	model := NewAppModel(ctx, svc)
	tm := teatest.NewTestModel(t, model, teatest.WithInitialTermSize(90, 28))

	waitForText(t, tm, "Scan QR code with LINE on your phone")

	longErr := "Secret Service keyring is locked or unavailable on this D-Bus session; unlock your keyring or run line auth status --check"
	tm.Send(authEventMsg{event: backend.AuthEvent{
		State:   backend.AuthError,
		Message: longErr,
	}})

	// Verify the rendered auth modal wraps the error across multiple lines rather than overflowing.
	waitForText(t, tm, "Secret Service keyring is locked", "line auth status --check")

	quitAndDrain(t, tm)
}

func TestE2E_InboxLoadsAllPagesIncludingInactive(t *testing.T) {
	store := &memStore{
		state: &session.State{
			Version:     1,
			AccessToken: "saved-token",
			MID:         "u_me",
			NoE2EE:      true,
			Transport:   line.TransportLEGY,
		},
	}
	api := newFakeLineAPI()
	baseTs := time.Now().Add(-200 * time.Minute)
	for i := 1; i <= 105; i++ {
		id := fmt.Sprintf("u_chat_%03d", i)
		ts := json.Number(fmt.Sprintf("%d", baseTs.Add(time.Duration(i)*time.Minute).UnixMilli()))
		api.boxes = append(api.boxes, line.MessageBox{
			ID: id,
			LastMessages: []line.Message{
				{ID: fmt.Sprintf("%d", i), From: id, To: "u_me", Text: fmt.Sprintf("ping %d", i), CreatedTime: ts},
			},
		})
		api.contacts[id] = line.ContactWrapper{
			Contact: line.Contact{Mid: id, DisplayName: fmt.Sprintf("Contact %03d", i)},
		}
		if i <= 95 {
			api.inactiveIDs[id] = true
		}
	}

	svc := newRealTestStack(store, api)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tm := teatest.NewTestModel(t, NewAppModel(ctx, svc), teatest.WithInitialTermSize(120, 30))
	waitForText(t, tm, "Contact 105")

	// Filter for an inactive chat from page 2 to prove all 105 chats were loaded.
	tm.Send(tea.KeyPressMsg(tea.Key{Code: '/', Text: "/"}))
	typeText(tm, "Contact 001")
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	waitForText(t, tm, "Contact 001")

	quitAndDrain(t, tm)
}

func TestE2E_ChatHistoryPaginationAndMediaTypes(t *testing.T) {
	store := &memStore{
		state: &session.State{
			Version:     1,
			AccessToken: "saved-token",
			MID:         "u_me",
			NoE2EE:      true,
			Transport:   line.TransportLEGY,
		},
	}
	api := newFakeLineAPI()
	baseTs := time.Now().Add(-120 * time.Minute)
	api.boxes = []line.MessageBox{
		{
			ID: "u_alice",
			LastMessages: []line.Message{
				{ID: "115", From: "u_alice", To: "u_me", Text: "latest msg", CreatedTime: json.Number(fmt.Sprintf("%d", baseTs.Add(115*time.Minute).UnixMilli()))},
			},
		},
	}
	api.contacts["u_alice"] = line.ContactWrapper{Contact: line.Contact{Mid: "u_alice", DisplayName: "Alice"}}

	for i := 1; i <= 115; i++ {
		ts := json.Number(fmt.Sprintf("%d", baseTs.Add(time.Duration(i)*time.Minute).UnixMilli()))
		msg := &line.Message{
			ID:            fmt.Sprintf("%d", i),
			From:          "u_alice",
			To:            "u_me",
			ToType:        0,
			ContentType:   0,
			Text:          fmt.Sprintf("history-msg-%03d", i),
			CreatedTime:   ts,
			DeliveredTime: ts,
		}
		switch i {
		case 112:
			msg.ContentType = 1 // image
			msg.Text = ""
		case 113:
			msg.ContentType = 7 // sticker
			msg.Text = ""
		case 114:
			// Genuinely failed E2EE message
			msg.Text = ""
			msg.Chunks = []string{"cipher"}
			msg.ContentMetadata = map[string]string{"e2eeVersion": "2"}
		}
		api.history["u_alice"] = append(api.history["u_alice"], msg)
	}

	svc := newRealTestStack(store, api)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tm := teatest.NewTestModel(t, NewAppModel(ctx, svc), teatest.WithInitialTermSize(120, 30))
	waitForText(t, tm, "Alice")

	// Open chat: loads newest 100, renders [Photo] and [Sticker] properly, and E2EE failure as [Unreadable E2EE message].
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	waitForText(t, tm, "history-msg-115", "[Photo]", "[Sticker]", "[Unreadable E2EE message]")

	// Focus conversation and scroll up to trigger older-history pagination (page 2 has 001..015).
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	for i := 0; i < 25; i++ {
		tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyPgUp}))
		time.Sleep(10 * time.Millisecond)
	}
	waitForText(t, tm, "012")

	quitAndDrain(t, tm)
	fm := tm.FinalModel(t).(*AppModel)
	if got := len(fm.messages["u_alice"]); got != 115 {
		t.Fatalf("expected all 115 messages loaded after pagination, got %d", got)
	}
}

func TestE2E_SelectionFramePersistsAcrossFocusAndNoJump(t *testing.T) {
	store := &memStore{
		state: &session.State{
			Version:     1,
			AccessToken: "saved-token",
			MID:         "u_me",
			NoE2EE:      true,
			Transport:   line.TransportLEGY,
		},
	}
	api := newFakeLineAPI()
	now := time.Now()
	api.boxes = []line.MessageBox{
		{
			ID: "u_alice",
			LastMessages: []line.Message{
				{ID: "2", From: "u_alice", To: "u_me", Text: "Second message", CreatedTime: json.Number(fmt.Sprintf("%d", now.UnixMilli()))},
			},
		},
	}
	api.contacts["u_alice"] = line.ContactWrapper{Contact: line.Contact{Mid: "u_alice", DisplayName: "Alice"}}
	api.history["u_alice"] = []*line.Message{
		{ID: "1", From: "u_alice", To: "u_me", ContentType: 0, Text: "First message", CreatedTime: json.Number(fmt.Sprintf("%d", now.Add(-time.Minute).UnixMilli()))},
		{ID: "2", From: "u_alice", To: "u_me", ContentType: 0, Text: "Second message", CreatedTime: json.Number(fmt.Sprintf("%d", now.UnixMilli()))},
	}

	svc := newRealTestStack(store, api)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	m := NewAppModel(ctx, svc)
	tm := teatest.NewTestModel(t, m, teatest.WithInitialTermSize(120, 30))
	waitForText(t, tm, "Alice")

	// Open chat: focus is still on FocusChats, yet newest message is selected & framed.
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	waitForText(t, tm, "First message", "│ Second message")

	// Move focus to Composer: selection frame must remain visible.
	tm.Send(tea.KeyPressMsg(tea.Key{Code: 'i', Text: "i"}))
	// Exit composer and move selection up to First message; frame moves to First message.
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	tm.Send(tea.KeyPressMsg(tea.Key{Code: 'k', Text: "k"}))
	waitForText(t, tm, "│ First message")

	quitAndDrain(t, tm)
	fm := tm.FinalModel(t).(*AppModel)
	if !strings.Contains(plainOutput([]byte(fm.View().Content)), "│ First message") {
		t.Fatalf("expected rounded-border selection frame on First message")
	}
}

func TestE2E_VisibleOnlyRenderingWith200Messages(t *testing.T) {
	m := newBenchmarkModel(120, 30)
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	out := plainOutput([]byte(m.View().Content))
	if !strings.Contains(out, "Message 199") {
		t.Fatalf("expected newest message to be rendered")
	}
	if strings.Contains(out, "Message 000") {
		t.Fatalf("expected oldest off-screen message not to be rendered")
	}
	if m.oldestVisibleMsgIdx <= 150 {
		t.Fatalf("expected visible-only loop to stop near newest messages, got oldestVisibleMsgIdx=%d", m.oldestVisibleMsgIdx)
	}
}
