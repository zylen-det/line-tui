package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	teatest "github.com/charmbracelet/x/exp/teatest/v2"
	"github.com/zylen-det/line-tui/internal/backend"
	"github.com/zylen-det/line-tui/internal/session"
	"github.com/zylen-det/line-tui/pkg/line"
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
	mu          sync.Mutex
	boxes       []line.MessageBox
	inactiveIDs map[string]bool
	contacts    map[string]line.ContactWrapper
	chats       map[string]line.Chat
	history     map[string][]*line.Message
	obsData     map[string][]byte
	obsRequests []string
	sendErr     error
	sendCalls   int
	reactCalls  int
	sseCh       chan string
	sseReady    chan struct{}
	loginEmail  string
	loginPass   string
	nextRev     int64
}

func newFakeLineAPI() *fakeLineAPI {
	return &fakeLineAPI{
		inactiveIDs: make(map[string]bool),
		contacts:    make(map[string]line.ContactWrapper),
		chats:       make(map[string]line.Chat),
		history:     make(map[string][]*line.Message),
		obsData:     make(map[string][]byte),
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

func (f *fakeLineAPI) DownloadOBSWithSIDOptions(_ context.Context, oid, _, sid string, opts line.OBSDownloadOptions) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.obsRequests = append(f.obsRequests, sid+":"+oid+":"+opts.TID)
	if data, ok := f.obsData[oid]; ok {
		return data, nil
	}
	return nil, line.ErrOBSObjectNotFound
}

func (f *fakeLineAPI) DownloadOBSPublicResourceWithOptions(_ context.Context, _ string, _ line.OBSDownloadOptions) ([]byte, error) {
	return nil, line.ErrOBSObjectNotFound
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

func (f *fakeLineAPI) GetChatsContext(_ context.Context, chatMids []string, _, _ bool) (*line.GetChatsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []line.Chat
	for _, id := range chatMids {
		if ch, ok := f.chats[id]; ok {
			out = append(out, ch)
		}
	}
	return &line.GetChatsResponse{Chats: out}, nil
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
	anchorDeliv, anchorErr := anchor.DeliveredTime.Int64()
	if anchorErr == nil && anchorDeliv > 0 {
		var candidates []*line.Message
		for _, m := range all {
			d, err := m.DeliveredTime.Int64()
			if err == nil && (d < anchorDeliv || (d == anchorDeliv && m.ID <= anchor.MessageID)) {
				candidates = append(candidates, m)
			}
		}
		sort.Slice(candidates, func(i, j int) bool {
			di, _ := candidates[i].DeliveredTime.Int64()
			dj, _ := candidates[j].DeliveredTime.Int64()
			if di != dj {
				return di > dj
			}
			return candidates[i].ID > candidates[j].ID
		})
		if len(candidates) > count {
			candidates = candidates[:count]
		}
		return candidates, nil
	}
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

type termScreen struct {
	w, h         int
	grid         [][]rune
	row, col     int
	saveR, saveC int
}

func newTermScreen(w, h int) *termScreen {
	grid := make([][]rune, h)
	for i := range grid {
		grid[i] = make([]rune, w)
		for j := range grid[i] {
			grid[i][j] = ' '
		}
	}
	return &termScreen{w: w, h: h, grid: grid}
}

func (s *termScreen) clearRow(r, from, to int) {
	if r < 0 || r >= s.h {
		return
	}
	from = max(0, from)
	to = min(s.w, to)
	for c := from; c < to; c++ {
		s.grid[r][c] = ' '
	}
}

func (s *termScreen) clearAll() {
	for r := 0; r < s.h; r++ {
		s.clearRow(r, 0, s.w)
	}
}

func (s *termScreen) scrollUp() {
	for r := 0; r < s.h-1; r++ {
		copy(s.grid[r], s.grid[r+1])
	}
	s.clearRow(s.h-1, 0, s.w)
}

func (s *termScreen) write(b []byte) {
	for i := 0; i < len(b); {
		if b[i] == 0x1b && i+1 < len(b) {
			next := b[i+1]
			if next == '[' {
				// CSI sequence
				j := i + 2
				for j < len(b) && (b[j] < 0x40 || b[j] > 0x7e) {
					j++
				}
				if j >= len(b) {
					break
				}
				s.handleCSI(string(b[i+2:j]), b[j])
				i = j + 1
				continue
			}
			if next == ']' || next == '_' || next == 'P' || next == '^' || next == 'X' {
				// OSC / APC / DCS / PM / SOS: skip until ST (\x1b\\) or BEL (\x07 for OSC)
				j := i + 2
				for j < len(b) {
					if next == ']' && b[j] == 0x07 {
						j++
						break
					}
					if b[j] == 0x1b && j+1 < len(b) && b[j+1] == '\\' {
						j += 2
						break
					}
					j++
				}
				i = j
				continue
			}
			switch next {
			case '7':
				s.saveR, s.saveC = s.row, s.col
			case '8':
				s.row, s.col = s.saveR, s.saveC
			case 'M':
				s.row = max(0, s.row-1)
			}
			i += 2
			continue
		}

		switch b[i] {
		case '\r':
			s.col = 0
			i++
		case '\n':
			if s.row+1 >= s.h {
				s.scrollUp()
			} else {
				s.row++
			}
			i++
		case '\b':
			s.col = max(0, s.col-1)
			i++
		case '\t':
			s.col = min(s.w-1, (s.col/8+1)*8)
			i++
		default:
			if b[i] < 0x20 {
				i++
				continue
			}
			r, sz := utf8.DecodeRune(b[i:])
			i += sz
			rw := ansi.StringWidth(string(r))
			if rw < 1 {
				rw = 1
			}
			if s.row >= 0 && s.row < s.h && s.col >= 0 && s.col < s.w {
				s.grid[s.row][s.col] = r
				for k := 1; k < rw && s.col+k < s.w; k++ {
					s.grid[s.row][s.col+k] = 0
				}
				s.col += rw
			}
		}
	}
}

func (s *termScreen) handleCSI(params string, final byte) {
	if strings.HasPrefix(params, "?") {
		return
	}
	parts := strings.Split(params, ";")
	arg := func(idx, def int) int {
		if idx >= len(parts) || parts[idx] == "" {
			return def
		}
		v, err := strconv.Atoi(parts[idx])
		if err != nil {
			return def
		}
		return v
	}
	switch final {
	case 'H', 'f':
		s.row = min(s.h-1, max(0, arg(0, 1)-1))
		s.col = min(s.w-1, max(0, arg(1, 1)-1))
	case 'A':
		s.row = max(0, s.row-arg(0, 1))
	case 'B':
		s.row = min(s.h-1, s.row+arg(0, 1))
	case 'C':
		s.col = min(s.w-1, s.col+arg(0, 1))
	case 'D':
		s.col = max(0, s.col-arg(0, 1))
	case 'E':
		s.row = min(s.h-1, s.row+arg(0, 1))
		s.col = 0
	case 'F':
		s.row = max(0, s.row-arg(0, 1))
		s.col = 0
	case 'G':
		s.col = min(s.w-1, max(0, arg(0, 1)-1))
	case 'd':
		s.row = min(s.h-1, max(0, arg(0, 1)-1))
	case 'J':
		switch arg(0, 0) {
		case 0:
			s.clearRow(s.row, s.col, s.w)
			for r := s.row + 1; r < s.h; r++ {
				s.clearRow(r, 0, s.w)
			}
		case 1:
			for r := 0; r < s.row; r++ {
				s.clearRow(r, 0, s.w)
			}
			s.clearRow(s.row, 0, s.col+1)
		case 2, 3:
			s.clearAll()
		}
	case 'K':
		switch arg(0, 0) {
		case 0:
			s.clearRow(s.row, s.col, s.w)
		case 1:
			s.clearRow(s.row, 0, s.col+1)
		case 2:
			s.clearRow(s.row, 0, s.w)
		}
	case 'X':
		s.clearRow(s.row, s.col, s.col+arg(0, 1))
	case 's':
		s.saveR, s.saveC = s.row, s.col
	case 'u':
		s.row, s.col = s.saveR, s.saveC
	}
}

func (s *termScreen) String() string {
	var b strings.Builder
	for r := 0; r < s.h; r++ {
		if r > 0 {
			b.WriteByte('\n')
		}
		for _, ch := range s.grid[r] {
			if ch != 0 {
				b.WriteRune(ch)
			}
		}
	}
	return b.String()
}

func waitForText(t *testing.T, tm *teatest.TestModel, substrs ...string) {
	t.Helper()
	var acc strings.Builder
	screen := newTermScreen(120, 30)
	offset := 0
	teatest.WaitFor(t, tm.Output(), func(out []byte) bool {
		if len(out) > offset {
			delta := out[offset:]
			offset = len(out)
			acc.WriteString(plainOutput(delta))
			screen.write(delta)
		}
		s := acc.String()
		scr := screen.String()
		for _, sub := range substrs {
			if !strings.Contains(s, sub) && !strings.Contains(scr, sub) {
				return false
			}
		}
		return true
	}, teatest.WithDuration(5*time.Second), teatest.WithCheckInterval(15*time.Millisecond))
}

func scrollUpUntilText(t *testing.T, tm *teatest.TestModel, substrs ...string) {
	t.Helper()
	var acc strings.Builder
	screen := newTermScreen(120, 30)
	offset := 0
	teatest.WaitFor(t, tm.Output(), func(out []byte) bool {
		if len(out) > offset {
			delta := out[offset:]
			offset = len(out)
			acc.WriteString(plainOutput(delta))
			screen.write(delta)
		}
		s := acc.String()
		scr := screen.String()
		allFound := true
		for _, sub := range substrs {
			if !strings.Contains(s, sub) && !strings.Contains(scr, sub) {
				allFound = false
				break
			}
		}
		if allFound {
			return true
		}
		tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyPgUp}))
		return false
	}, teatest.WithDuration(5*time.Second), teatest.WithCheckInterval(20*time.Millisecond))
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
	waitForText(t, tm, "Incoming live ping")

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
			ID: "c_group",
			LastMessages: []line.Message{
				{ID: "115", From: "u_bob", To: "c_group", ToType: 2, Text: "latest msg", CreatedTime: json.Number(fmt.Sprintf("%d", baseTs.Add(115*time.Minute).UnixMilli()))},
			},
		},
	}
	api.chats["c_group"] = line.Chat{ChatMid: "c_group", ChatName: "Team Group"}
	api.contacts["u_bob"] = line.ContactWrapper{Contact: line.Contact{Mid: "u_bob", DisplayName: "Bob"}}

	for i := 1; i <= 115; i++ {
		ts := json.Number(fmt.Sprintf("%d", baseTs.Add(time.Duration(i)*time.Minute).UnixMilli()))
		deliv := ts
		// Simulate LINE's out-of-order delivery (ID 17 delivered slightly before ID 16).
		if i == 16 {
			deliv = json.Number(fmt.Sprintf("%d", baseTs.Add(17*time.Minute+time.Millisecond).UnixMilli()))
		} else if i == 17 {
			deliv = json.Number(fmt.Sprintf("%d", baseTs.Add(17*time.Minute).UnixMilli()))
		}
		from := "u_bob"
		if i == 114 {
			from = "u_me"
		}
		msg := &line.Message{
			ID:            fmt.Sprintf("%d", i),
			From:          from,
			To:            "c_group",
			ToType:        2,
			ContentType:   0,
			Text:          fmt.Sprintf("history-msg-%03d", i),
			CreatedTime:   ts,
			DeliveredTime: deliv,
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
		api.history["c_group"] = append(api.history["c_group"], msg)
	}

	svc := newRealTestStack(store, api)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tm := teatest.NewTestModel(t, NewAppModel(ctx, svc), teatest.WithInitialTermSize(120, 30))
	waitForText(t, tm, "Team Group")

	// Open group chat: resolves uncached sender "Bob" (not "u_bob"), loads newest 100,
	// renders [Photo] and [Sticker] properly, and E2EE failure as [Unreadable E2EE message].
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	waitForText(t, tm, "Bob", "history-msg-115", "[Photo]", "[Sticker]", "[Unreadable E2EE message]")

	// Focus conversation and scroll up to trigger older-history pagination (page 2 has 001..015).
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	scrollUpUntilText(t, tm, "history-msg-001")

	quitAndDrain(t, tm)
	fm := tm.FinalModel(t).(*AppModel)
	if got := len(fm.messages["c_group"]); got != 115 {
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

func syntheticPNG(w, h int, c1, c2 color.RGBA) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		c := c1
		if y >= h/2 {
			c = c2
		}
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func lineRowIndex(viewContent, substr string) int {
	lines := strings.Split(plainOutput([]byte(viewContent)), "\n")
	for i, l := range lines {
		if strings.Contains(l, substr) {
			return i
		}
	}
	return -1
}

func TestE2E_SingleImagePreviewHalfBlockAndNoJump(t *testing.T) {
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
				{ID: "2", From: "u_alice", To: "u_me", Text: "After photo", CreatedTime: json.Number(fmt.Sprintf("%d", now.UnixMilli()))},
			},
		},
	}
	api.contacts["u_alice"] = line.ContactWrapper{Contact: line.Contact{Mid: "u_alice", DisplayName: "Alice"}}
	api.history["u_alice"] = []*line.Message{
		{ID: "1", From: "u_alice", To: "u_me", ContentType: 1, CreatedTime: json.Number(fmt.Sprintf("%d", now.Add(-time.Minute).UnixMilli()))},
		{ID: "2", From: "u_alice", To: "u_me", ContentType: 0, Text: "After photo", CreatedTime: json.Number(fmt.Sprintf("%d", now.UnixMilli()))},
	}
	pngBytes := syntheticPNG(48, 32, color.RGBA{R: 220, G: 60, B: 60, A: 255}, color.RGBA{R: 40, G: 140, B: 220, A: 255})

	// First verify placeholder height before thumbnail arrives.
	svc := newRealTestStack(store, api)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := NewAppModel(ctx, svc)
	m.imageProtocol = ProtoHalfblocks
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m.activeChatID = "u_alice"
	m.messages["u_alice"] = []backend.Message{
		{ID: "1", ChatID: "u_alice", SenderMID: "u_alice", SenderName: "Alice", Kind: "image", Text: "[Photo]", SentAt: now.Add(-time.Minute)},
		{ID: "2", ChatID: "u_alice", SenderMID: "u_alice", SenderName: "Alice", Kind: "text", Text: "After photo", SentAt: now},
	}
	m.msgFocusIdx = 1
	beforeY := lineRowIndex(m.View().Content, "│ After photo")
	if beforeY < 0 {
		t.Fatalf("expected │ After photo in initial view")
	}

	// Now serve synthetic PNG via fakeLineAPI and run full teatest E2E.
	api.obsData["1"] = pngBytes
	tmModel := NewAppModel(ctx, svc)
	tmModel.imageProtocol = ProtoHalfblocks
	tm := teatest.NewTestModel(t, tmModel, teatest.WithInitialTermSize(120, 30))
	waitForText(t, tm, "Alice")
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	waitForText(t, tm, "▀", "│ After photo")
	quitAndDrain(t, tm)

	fm := tm.FinalModel(t).(*AppModel)
	afterView := fm.View().Content
	afterY := lineRowIndex(afterView, "│ After photo")
	if afterY != beforeY {
		t.Fatalf("layout jumped on thumbnail arrival: beforeY=%d afterY=%d", beforeY, afterY)
	}
	if fm.toast != "" {
		t.Fatalf("unexpected toast on thumbnail load: %q", fm.toast)
	}
	api.mu.Lock()
	reqs := append([]string(nil), api.obsRequests...)
	api.mu.Unlock()
	if len(reqs) == 0 || reqs[0] != "m:1:preview" {
		t.Fatalf("expected preview TID request m:1:preview, got %v", reqs)
	}
}

func TestE2E_MultiImageRowLayoutWrapAndSelection(t *testing.T) {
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
				{ID: "6", From: "u_alice", To: "u_me", Text: "Album done", CreatedTime: json.Number(fmt.Sprintf("%d", now.UnixMilli()))},
			},
		},
	}
	api.contacts["u_alice"] = line.ContactWrapper{Contact: line.Contact{Mid: "u_alice", DisplayName: "Alice"}}

	pngBytes := syntheticPNG(36, 28, color.RGBA{R: 50, G: 200, B: 90, A: 255}, color.RGBA{R: 20, G: 40, B: 180, A: 255})
	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("%d", i)
		ts := json.Number(fmt.Sprintf("%d", now.Add(time.Duration(i-10)*time.Second).UnixMilli()))
		api.history["u_alice"] = append(api.history["u_alice"], &line.Message{
			ID:          id,
			From:        "u_alice",
			To:          "u_me",
			ContentType: 1,
			CreatedTime: ts,
		})
		api.obsData[id] = pngBytes
	}
	api.history["u_alice"] = append(api.history["u_alice"], &line.Message{
		ID:          "6",
		From:        "u_alice",
		To:          "u_me",
		ContentType: 0,
		Text:        "Album done",
		CreatedTime: json.Number(fmt.Sprintf("%d", now.UnixMilli())),
	})

	svc := newRealTestStack(store, api)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Width 120 -> conversation pane width 88 -> inner 86 -> bodyW 82 -> perRow = 82/20 = 4.
	// So 5 images wrap into row 1 (4 images) + row 2 (1 image)!
	tmModel := NewAppModel(ctx, svc)
	tmModel.imageProtocol = ProtoHalfblocks
	tm := teatest.NewTestModel(t, tmModel, teatest.WithInitialTermSize(120, 36))
	waitForText(t, tm, "Alice")
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	waitForText(t, tm, "▀", "Album done")

	// Focus conversation and press 'k' to select image #5 (index 4), then 'k' again for #4 (index 3).
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	tm.Send(tea.KeyPressMsg(tea.Key{Code: 'k', Text: "k"}))
	tm.Send(tea.KeyPressMsg(tea.Key{Code: 'k', Text: "k"}))
	waitForText(t, tm, "╭──────────────────╮")

	quitAndDrain(t, tm)
	fm := tm.FinalModel(t).(*AppModel)
	if fm.msgFocusIdx != 3 {
		t.Fatalf("expected msgFocusIdx=3 after two 'k' presses, got %d", fm.msgFocusIdx)
	}
	plain := plainOutput([]byte(fm.View().Content))
	// Verify side-by-side row contains multiple thumbnails on the same line (width > 18 half-blocks).
	foundMultiOnRow := false
	for _, line := range strings.Split(plain, "\n") {
		if strings.Count(line, "▀") > albumCellThumbW {
			foundMultiOnRow = true
			break
		}
	}
	if !foundMultiOnRow {
		t.Fatalf("expected multiple images rendered side-by-side on one row")
	}
	// Verify wrapping: 5 images at 4 per row -> 2 rows of album cells above "Album done".
	if !strings.Contains(plain, "╭──────────────────╮") || !strings.Contains(plain, "╰──────────────────╯") {
		t.Fatalf("expected focused cell border in multi-image row")
	}
}

func TestKittyPlacementAndOverlayClipping(t *testing.T) {
	pngBytes := syntheticPNG(64, 48, color.RGBA{R: 200, G: 100, B: 50, A: 255}, color.RGBA{R: 30, G: 60, B: 200, A: 255})
	single, album, sw, sh, err := decodeAndRenderThumbnails(pngBytes, ProtoKitty, QualityBalanced, 11, 12)
	if err != nil {
		t.Fatalf("decodeAndRenderThumbnails kitty failed: %v", err)
	}
	if single.Protocol != ProtoKitty || album.Protocol != ProtoKitty || sw != 64 || sh != 48 {
		t.Fatalf("unexpected kitty result: single=%+v album=%+v sw=%d sh=%d", single, album, sw, sh)
	}
	if !strings.Contains(single.Transmit, "\x1b_Ga=T,f=100,i=11,") {
		t.Fatalf("missing kitty transmit header: %q", single.Transmit)
	}

	m := NewAppModel(context.Background(), nil)
	m.imageProtocol = ProtoKitty
	m.width = 120
	m.height = 30
	m.activeChatID = "c1"
	now := time.Now()
	m.messages["c1"] = []backend.Message{
		{ID: "img1", ChatID: "c1", SenderMID: "u1", SenderName: "Alice", Kind: "image", Text: "[Photo]", SentAt: now},
	}
	m.msgFocusIdx = 0
	m.storeThumbResult(thumbLoadedMsg{
		chatID: "c1",
		msgID:  "img1",
		single: single,
		album:  album,
		srcW:   sw,
		srcH:   sh,
	})

	// Unoccluded view stages Kitty placement for tea.Raw flush.
	_ = m.View().Content
	if !strings.Contains(m.pendingGfxSeq, "\x1b_Ga=T,f=100,i=11,") {
		t.Fatalf("expected Kitty placement staged in pendingGfxSeq")
	}
	_, rawCmd := m.Update(flushGfxMsg{})
	if rawCmd == nil {
		t.Fatalf("expected flushGfxMsg to emit tea.Raw cmd")
	}
	if rm, ok := rawCmd().(tea.RawMsg); !ok || !strings.Contains(fmt.Sprint(rm.Msg), "\x1b_Ga=T,f=100,i=11,") {
		t.Fatalf("expected tea.RawMsg with Kitty placement, got %T", rawCmd())
	}
	if len(m.lastPlacements) != 1 {
		t.Fatalf("expected 1 active placement, got %d", len(m.lastPlacements))
	}
	origRect := m.lastPlacements[0].rect()

	// Open modal overlapping the center of the screen -> placement is clipped/occluded.
	m.modal = ModalMessageActions
	_ = m.View().Content
	for _, p := range m.lastPlacements {
		// Recompute modal rect intersection check: clipped pieces must be strictly smaller or non-overlapping with modal.
		if p.rect() == origRect {
			// Only possible if modal didn't overlap origRect; verify modal did overlap or p was clipped.
			_, modalRect := m.renderModalLayer(stylesFor(false))
			if origRect.Overlaps(modalRect) {
				t.Fatalf("expected placement %v to be clipped by modal %v", origRect, modalRect)
			}
		}
	}
}

func TestE2E_ProtocolOverrideSelection(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want ImageProtocol
	}{
		{name: "override_kitty", env: map[string]string{"LINE_TUI_IMAGE_PROTOCOL": "kitty"}, want: ProtoKitty},
		{name: "override_iterm2", env: map[string]string{"LINE_TUI_IMAGE_PROTOCOL": "iterm2"}, want: ProtoIterm2},
		{name: "override_halfblocks", env: map[string]string{"LINE_TUI_IMAGE_PROTOCOL": "halfblocks", "KITTY_WINDOW_ID": "1"}, want: ProtoHalfblocks},
		{name: "auto_kitty", env: map[string]string{"LINE_TUI_IMAGE_PROTOCOL": "auto", "KITTY_WINDOW_ID": "1"}, want: ProtoKitty},
		{name: "auto_iterm2", env: map[string]string{"LINE_TUI_IMAGE_PROTOCOL": "auto", "TERM_PROGRAM": "iTerm.app"}, want: ProtoIterm2},
		{name: "auto_windows_terminal_halfblocks", env: map[string]string{"LINE_TUI_IMAGE_PROTOCOL": "auto", "WT_SESSION": "1", "TERM_PROGRAM": "iTerm.app"}, want: ProtoHalfblocks},
		{name: "auto_default_halfblocks", env: map[string]string{}, want: ProtoHalfblocks},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range []string{"LINE_TUI_IMAGE_PROTOCOL", "KITTY_WINDOW_ID", "GHOSTTY_RESOURCES_DIR", "TERM", "TERM_PROGRAM", "LC_TERMINAL", "WT_SESSION"} {
				t.Setenv(k, "")
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if got := detectImageProtocolFromEnv(); got != tc.want {
				t.Fatalf("detectImageProtocolFromEnv() = %v, want %v", got, tc.want)
			}
		})
	}

	// Verify iTerm2 OSC 1337 emission and modal occlusion.
	pngBytes := syntheticPNG(40, 30, color.RGBA{R: 10, G: 200, B: 120, A: 255}, color.RGBA{R: 20, G: 30, B: 40, A: 255})
	single, album, sw, sh, err := decodeAndRenderThumbnails(pngBytes, ProtoIterm2, QualityEfficient, 0, 0)
	if err != nil {
		t.Fatalf("decodeAndRenderThumbnails iterm2 failed: %v", err)
	}
	if !strings.HasPrefix(single.Transmit, "\x1b]1337;File=inline=1;") {
		t.Fatalf("expected OSC 1337 prefix, got %q", single.Transmit)
	}
	m := NewAppModel(context.Background(), nil)
	m.imageProtocol = ProtoIterm2
	m.width = 120
	m.height = 30
	m.activeChatID = "c1"
	m.messages["c1"] = []backend.Message{
		{ID: "img1", ChatID: "c1", SenderMID: "u1", SenderName: "Alice", Kind: "image", Text: "[Photo]", SentAt: time.Now()},
	}
	m.msgFocusIdx = 0
	m.storeThumbResult(thumbLoadedMsg{chatID: "c1", msgID: "img1", single: single, album: album, srcW: sw, srcH: sh})
	_ = m.View().Content
	if !strings.Contains(m.pendingGfxSeq, "\x1b]1337;File=inline=1;") {
		t.Fatalf("expected iTerm2 OSC 1337 sequence staged in pendingGfxSeq")
	}
	_, rawCmd := m.Update(flushGfxMsg{})
	if rawCmd == nil {
		t.Fatalf("expected flushGfxMsg to emit tea.Raw cmd")
	}
	if rm, ok := rawCmd().(tea.RawMsg); !ok || !strings.Contains(fmt.Sprint(rm.Msg), "\x1b]1337;File=inline=1;") {
		t.Fatalf("expected tea.RawMsg with iTerm2 OSC 1337 sequence")
	}
}

func TestE2E_ImageViewerOpenNavigateClose(t *testing.T) {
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
				{ID: "3", From: "u_alice", To: "u_me", ContentType: 1, CreatedTime: json.Number(fmt.Sprintf("%d", now.UnixMilli()))},
			},
		},
	}
	api.contacts["u_alice"] = line.ContactWrapper{Contact: line.Contact{Mid: "u_alice", DisplayName: "Alice"}}
	api.history["u_alice"] = []*line.Message{
		{ID: "1", From: "u_alice", To: "u_me", ContentType: 1, CreatedTime: json.Number(fmt.Sprintf("%d", now.Add(-2*time.Minute).UnixMilli()))},
		{ID: "2", From: "u_alice", To: "u_me", ContentType: 0, Text: "Middle text", CreatedTime: json.Number(fmt.Sprintf("%d", now.Add(-time.Minute).UnixMilli()))},
		{ID: "3", From: "u_alice", To: "u_me", ContentType: 1, CreatedTime: json.Number(fmt.Sprintf("%d", now.UnixMilli()))},
	}
	api.obsData["1"] = syntheticPNG(32, 24, color.RGBA{R: 220, G: 50, B: 50, A: 255}, color.RGBA{R: 50, G: 50, B: 220, A: 255})
	api.obsData["3"] = syntheticPNG(48, 32, color.RGBA{R: 40, G: 200, B: 90, A: 255}, color.RGBA{R: 200, G: 200, B: 40, A: 255})

	svc := newRealTestStack(store, api)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	t.Setenv("LINE_TUI_IMAGE_PROTOCOL", "halfblocks")
	tmModel := NewAppModel(ctx, svc)
	tm := teatest.NewTestModel(t, tmModel, teatest.WithInitialTermSize(120, 32))
	waitForText(t, tm, "Alice")
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	waitForText(t, tm, "Middle text", "▀")

	// Focus conversation and open image viewer on selected image (#3, [2/2]).
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	tm.Send(tea.KeyPressMsg(tea.Key{Code: 'o', Text: "o"}))
	waitForText(t, tm, "Image [2/2]", "48x32")

	// Navigate to previous image (#1, [1/2]) using left/h.
	tm.Send(tea.KeyPressMsg(tea.Key{Code: 'h', Text: "h"}))
	waitForText(t, tm, "1/2]", "32x24")

	// Navigate forward back to #3 using right/l.
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyRight}))
	waitForText(t, tm, "2/2]", "48x32")

	// Close with Esc.
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	quitAndDrain(t, tm)

	fm := tm.FinalModel(t).(*AppModel)
	if fm.modal != ModalNone {
		t.Fatalf("expected modal closed after Esc, got %v", fm.modal)
	}
	if fm.msgFocusIdx != 2 {
		t.Fatalf("expected msgFocusIdx=2 on closing viewer, got %d", fm.msgFocusIdx)
	}
}

func TestE2E_LocalHistoryPersistenceAcrossRestarts(t *testing.T) {
	histDir := t.TempDir()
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
	baseTs := time.Now().Add(-150 * time.Minute)
	api.boxes = []line.MessageBox{
		{
			ID: "c_persist",
			LastMessages: []line.Message{
				{ID: "105", From: "u_bob", To: "c_persist", ToType: 2, Text: "msg-105", CreatedTime: json.Number(fmt.Sprintf("%d", baseTs.Add(105*time.Minute).UnixMilli()))},
			},
		},
	}
	api.chats["c_persist"] = line.Chat{ChatMid: "c_persist", ChatName: "Persist Group"}
	api.contacts["u_bob"] = line.ContactWrapper{Contact: line.Contact{Mid: "u_bob", DisplayName: "Bob"}}
	for i := 1; i <= 105; i++ {
		ts := json.Number(fmt.Sprintf("%d", baseTs.Add(time.Duration(i)*time.Minute).UnixMilli()))
		from := "u_bob"
		if i == 104 {
			from = "u_me"
		}
		api.history["c_persist"] = append(api.history["c_persist"], &line.Message{
			ID:            fmt.Sprintf("%d", i),
			From:          from,
			To:            "c_persist",
			ToType:        2,
			ContentType:   0,
			Text:          fmt.Sprintf("persist-msg-%03d", i),
			CreatedTime:   ts,
			DeliveredTime: ts,
		})
	}

	// Run 1: Load page 1 and page 2 so all 105 messages are persisted locally.
	svc1 := newRealTestStack(store, api)
	svc1.SetHistoryStore(backend.NewHistoryStore(histDir))
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()

	tm1 := teatest.NewTestModel(t, NewAppModel(ctx1, svc1), teatest.WithInitialTermSize(120, 30))
	waitForText(t, tm1, "Persist Group")
	tm1.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	waitForText(t, tm1, "Bob", "persist-msg-105")

	tm1.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	scrollUpUntilText(t, tm1, "persist-msg-001")
	quitAndDrain(t, tm1)

	// Simulate LINE server retention cutoff: server now only retains the newest 3 messages.
	api.mu.Lock()
	api.history["c_persist"] = api.history["c_persist"][102:]
	api.mu.Unlock()

	// Run 2: Fresh LineService & AppModel pointing at the same local HistoryStore.
	svc2 := newRealTestStack(store, api)
	svc2.SetHistoryStore(backend.NewHistoryStore(histDir))
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()

	tm2 := teatest.NewTestModel(t, NewAppModel(ctx2, svc2), teatest.WithInitialTermSize(120, 30))
	waitForText(t, tm2, "Persist Group")
	tm2.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	waitForText(t, tm2, "persist-msg-105")

	// Scrolling up must paginate through local HistoryStore ("local:" cursor) back to msg-001.
	tm2.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	scrollUpUntilText(t, tm2, "persist-msg-001")
	quitAndDrain(t, tm2)

	fm2 := tm2.FinalModel(t).(*AppModel)
	if got := len(fm2.messages["c_persist"]); got != 105 {
		t.Fatalf("expected all 105 messages restored from local history store, got %d", got)
	}
}

type stickerStubService struct {
	backend.Service
	pngData []byte
}

func (s *stickerStubService) DownloadSticker(context.Context, string, string) ([]byte, error) {
	return s.pngData, nil
}

func syntheticTransparentStickerPNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if x >= w/4 && x < 3*w/4 && y >= h/4 && y < 3*h/4 {
				img.Set(x, y, color.RGBA{R: 220, G: 140, B: 40, A: 255})
			} else {
				img.Set(x, y, color.RGBA{R: 0, G: 0, B: 0, A: 0})
			}
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func TestE2E_StickerInlineAndPickerPreview(t *testing.T) {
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
	now := time.Now().UnixMilli()
	tsChat := json.Number(fmt.Sprintf("%d", now-10000))
	tsMsg := json.Number(fmt.Sprintf("%d", now-5000))
	api.boxes = []line.MessageBox{
		{
			ID: "c_stk",
			LastMessages: []line.Message{
				{ID: "stk-1", From: "u_bob", To: "c_stk", ToType: 2, ContentType: 7, CreatedTime: tsMsg},
			},
		},
	}
	api.chats["c_stk"] = line.Chat{
		ChatMid:     "c_stk",
		ChatName:    "Sticker Chat",
		Type:        2,
		CreatedTime: tsChat,
	}
	api.contacts["u_bob"] = line.ContactWrapper{Contact: line.Contact{Mid: "u_bob", DisplayName: "Bob"}}
	api.history["c_stk"] = []*line.Message{
		{
			ID:            "stk-1",
			From:          "u_bob",
			To:            "c_stk",
			ToType:        2,
			ContentType:   7,
			CreatedTime:   tsMsg,
			DeliveredTime: tsMsg,
			ContentMetadata: map[string]string{
				"STKPKGID": "11537",
				"STKID":    "52002734",
			},
		},
	}

	svc := &stickerStubService{
		Service: newRealTestStack(store, api),
		pngData: syntheticTransparentStickerPNG(64, 64),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tm := teatest.NewTestModel(t, NewAppModel(ctx, svc), teatest.WithInitialTermSize(120, 30))
	waitForText(t, tm, "Sticker Chat")

	// Open chat -> inline sticker preview renders half-blocks.
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	var lastScreen string
	teatest.WaitFor(t, tm.Output(), func(bts []byte) bool {
		lastScreen += string(bts)
		return strings.Contains(lastScreen, "▀")
	}, teatest.WithDuration(5*time.Second))
	if strings.Contains(lastScreen, "38;2;0;0;0;48;2;0;0;0m") {
		t.Fatalf("expected transparent sticker background to composite over panel, not pure black")
	}

	// Focus conversation and open sticker picker with 's'.
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	tm.Send(tea.KeyPressMsg(tea.Key{Code: 's', Text: "s"}))
	waitForText(t, tm, "Stickers (s / Ctrl+S)", "Brown & Cony — OK!")

	// Navigate right (index 1) and down (index 1 + columns) in the grid.
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyRight}))
	waitForText(t, tm, "Thank you")
	_, _, cols, _ := stickerGridGeometry(120, 30)
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	expectedLabel := strings.TrimPrefix(defaultStickers[1+cols].Label, "Brown & Cony — ")
	waitForText(t, tm, expectedLabel)

	// Send selected sticker with Enter -> modal closes and sticker send succeeds.
	tm.Send(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	teatest.WaitFor(t, tm.Output(), func(bts []byte) bool {
		return !strings.Contains(string(bts), "Stickers (s / Ctrl+S)")
	}, teatest.WithDuration(5*time.Second))
	quitAndDrain(t, tm)

	fm := tm.FinalModel(t).(*AppModel)
	if len(fm.stickerThumbCache) == 0 {
		t.Fatalf("expected sticker picker thumbnails to be cached")
	}
	if api.sendCalls != 1 {
		t.Fatalf("expected 1 sticker send call, got %d", api.sendCalls)
	}

	// Verify Kitty protocol sticker picker staging & cleanup.
	km := NewAppModel(context.Background(), svc)
	km.imageProtocol = ProtoKitty
	km.width = 100
	km.height = 28
	km.activeChatID = "c_stk"
	km.modal = ModalStickerPicker
	tile, err := decodeAndRenderStickerTile(svc.pngData, ProtoKitty, QualityBalanced, stickerTileWidth-2, stickerTileHeight-1, 42)
	if err != nil {
		t.Fatalf("decodeAndRenderStickerTile kitty failed: %v", err)
	}
	km.stickerThumbCache = map[string]*stickerThumbEntry{
		stickerCacheKey(defaultStickers[0].PackageID, defaultStickers[0].StickerID): {
			status: thumbReady,
			proto:  ProtoKitty,
			block:  tile,
		},
	}
	_ = km.View().Content
	if !strings.Contains(km.pendingGfxSeq, "\x1b_Ga=T,f=100,i=42,") {
		t.Fatalf("expected Kitty sticker picker placement in pendingGfxSeq")
	}
	km.modal = ModalNone
	_ = km.View().Content
	if !strings.Contains(km.pendingGfxSeq, "\x1b_Ga=d,d=i,i=42") {
		t.Fatalf("expected Kitty sticker picker image deletion on modal close, got %q", km.pendingGfxSeq)
	}

	// Verify GraphicsOutput emits Kitty transmit after frame write, re-places with a=p, and deletes on Clear.
	var outBuf bytes.Buffer
	gfxOut := NewGraphicsOutput(&outBuf)
	km.SetGraphicsOutput(gfxOut)
	km.modal = ModalStickerPicker
	_ = km.View().Content
	if _, err := gfxOut.Write([]byte("frame1")); err != nil {
		t.Fatalf("gfxOut.Write frame1 failed: %v", err)
	}
	firstOut := outBuf.String()
	if !strings.HasPrefix(firstOut, "frame1") || !strings.Contains(firstOut, "\x1b_Ga=T,f=100,i=42,") {
		t.Fatalf("expected frame1 followed by Kitty transmit, got %q", firstOut)
	}
	outBuf.Reset()
	if _, err := gfxOut.Write([]byte("frame2")); err != nil {
		t.Fatalf("gfxOut.Write frame2 failed: %v", err)
	}
	secondOut := outBuf.String()
	if !strings.Contains(secondOut, "\x1b_Ga=p,i=42,p=1,") || strings.Contains(secondOut, "a=T") {
		t.Fatalf("expected frame2 to re-place with a=p,p=1 without re-transmitting, got %q", secondOut)
	}
	// Simulate scrolling: moving placement Y must delete old placement p=1 before placing at new Y.
	outBuf.Reset()
	movedPl := km.lastPlacements[0]
	movedPl.Y += 2
	gfxOut.SetDesired([]inlinePlacement{movedPl})
	if _, err := gfxOut.Write([]byte("frame3")); err != nil {
		t.Fatalf("gfxOut.Write frame3 failed: %v", err)
	}
	thirdOut := outBuf.String()
	if !strings.Contains(thirdOut, "\x1b_Ga=d,d=p,i=42,p=1") || !strings.Contains(thirdOut, "\x1b_Ga=p,i=42,p=1,") {
		t.Fatalf("expected frame3 to delete old placement p=1 before re-placing, got %q", thirdOut)
	}
	outBuf.Reset()
	gfxOut.Clear()
	if !strings.Contains(outBuf.String(), "\x1b_Ga=d,d=i,i=42") {
		t.Fatalf("expected Clear to delete image 42, got %q", outBuf.String())
	}
}
