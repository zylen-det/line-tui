package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/kongesque/line-cli/internal/messaging"
	"github.com/kongesque/line-cli/internal/session"
	"github.com/kongesque/line-cli/pkg/line"
)

type e2eStore struct {
	mu    sync.Mutex
	state *session.State
}

func (s *e2eStore) Load() (*session.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == nil {
		return nil, session.ErrNotFound
	}
	cp := *s.state
	return &cp, nil
}

func (s *e2eStore) Save(st *session.State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := *st
	s.state = &cp
	return nil
}

func (s *e2eStore) Delete() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = nil
	return nil
}

type rewriteTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (rt *rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("X-Orig-Host", req.URL.Host)
	clone.URL.Scheme = rt.target.Scheme
	clone.URL.Host = rt.target.Host
	return rt.base.RoundTrip(clone)
}

type fakeLINEServer struct {
	mu             sync.Mutex
	srv            *httptest.Server
	calls          []string
	sentMessages   []line.Message
	readReceipts   []string
	reactions      []string
	unsent         []string
	acceptedInv    []string
	rejectedInv    []string
	blocked        []string
	obsUploads     map[string][]byte
	obsDownloads   map[string][]byte
	forceAuthMethod string
	noE2EEPeer     bool
	sseEvents      []struct{ event, data string }
	logoutCalls    int
	refreshCalls   int
	profileName    string
	requireToken   string
}

func newFakeLINEServer(t *testing.T) *fakeLINEServer {
	t.Helper()
	f := &fakeLINEServer{
		obsUploads:   make(map[string][]byte),
		obsDownloads: map[string][]byte{"102": []byte("\x89PNG\r\n\x1a\nfake-image-bytes")},
		profileName:  "Self\x1b[31mUser",
		requireToken: "tok-1",
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeLINEServer) handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/api/auth/tokenRefresh" {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.refreshCalls++
		f.requireToken = "tok-2"
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0, "message": "",
			"data": line.TokenV3IssueResult{AccessToken: "tok-2", RefreshToken: "ref-2", DurationUntilRefreshSec: "3600"},
		})
		return
	}
	if strings.HasPrefix(r.URL.Path, "/r/talk/") {
		f.handleOBS(w, r)
		return
	}
	body, _ := io.ReadAll(r.Body)
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/talk/thrift/Talk/"), "/")
	if len(parts) != 2 {
		http.Error(w, "unknown path: "+r.URL.Path, http.StatusNotFound)
		return
	}
	method := parts[1]

	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, method)

	if f.forceAuthMethod != "" && method == f.forceAuthMethod {
		f.forceAuthMethod = ""
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":    10051,
			"message": "RESPONSE_ERROR",
			"data":    map[string]any{"name": "TalkException", "code": 1, "reason": "MUST_REFRESH_V3_TOKEN"},
		})
		return
	}

	var args []json.RawMessage
	_ = json.Unmarshal(body, &args)

	reply := func(data any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "message": "", "data": data})
	}

	switch method {
	case "getProfile":
		reply(line.Profile{Mid: "u-self", DisplayName: f.profileName})
	case "refresh":
		f.refreshCalls++
		f.requireToken = "tok-2"
		reply(line.TokenV3IssueResult{AccessToken: "tok-2", RefreshToken: "ref-2", DurationUntilRefreshSec: "3600"})
	case "logoutV2", "logoutZ":
		f.logoutCalls++
		reply(map[string]any{})
	case "getMessageBoxes":
		reply(line.MessageBoxesResponse{
			MessageBoxes: []line.MessageBox{
				{ID: "u-alice", UnreadCount: "2", LastMessages: []line.Message{{ID: "101", Text: "hi", CreatedTime: "1700000000000"}}},
				{ID: "c-group", UnreadCount: "0", LastMessages: []line.Message{{ID: "102", Text: "group hi", CreatedTime: "1700000001000"}}},
			},
		})
	case "getAllContactIds":
		reply([]string{"u-alice", "u-bob"})
	case "getContactsV2":
		reply(line.ContactsResponse{
			Contacts: map[string]line.ContactWrapper{
				"u-alice": {Contact: line.Contact{Mid: "u-alice", DisplayName: "Alice"}},
				"u-bob":   {Contact: line.Contact{Mid: "u-bob", DisplayName: "Bob"}},
			},
		})
	case "getBlockedContactIds":
		reply([]string{"u-bob"})
	case "getBlockedRecommendationIds":
		reply([]string{})
	case "setContactBlocked":
		f.blocked = append(f.blocked, string(body))
		reply(map[string]any{})
	case "getChats":
		reply(line.GetChatsResponse{
			Chats: []line.Chat{{
				ChatMid:  "c-group",
				ChatName: "Team Chat",
				Extra:    line.ChatExtra{GroupExtra: &line.GroupExtra{MemberMids: line.FlexibleMidMap{"u-self": true, "u-alice": true}, InviteeMids: line.FlexibleMidMap{"u-bob": true}}},
			}},
		})
	case "getAllChatMids":
		reply(line.GetAllChatMidsResponse{MemberChatMids: []string{"c-group"}, InvitedChatMids: []string{"c" + strings.Repeat("a", 32)}})
	case "acceptChatInvitation":
		f.acceptedInv = append(f.acceptedInv, string(body))
		reply(map[string]any{})
	case "rejectChatInvitation":
		f.rejectedInv = append(f.rejectedInv, string(body))
		reply(map[string]any{})
	case "getRecentMessagesV2":
		reply([]line.Message{
			{ID: "101", From: "u-alice", To: "u-self", Text: "hello from alice", CreatedTime: "1700000000000", DeliveredTime: "1700000000000"},
			{ID: "102", From: "u-alice", To: "u-self", ContentType: 1, CreatedTime: "1700000001000", DeliveredTime: "1700000001000"},
			{ID: "1001", From: "u-self", To: "u-alice", Text: "hi there", CreatedTime: "1700000002000", DeliveredTime: "1700000002000"},
		})
	case "negotiateE2EEPublicKey":
		if f.noE2EEPeer {
			reply(line.E2EEPublicKey{SpecVersion: -1})
			return
		}
		reply(line.E2EEPublicKey{SpecVersion: -1})
	case "sendMessage":
		var msg line.Message
		if len(args) >= 2 {
			_ = json.Unmarshal(args[1], &msg)
		}
		f.sentMessages = append(f.sentMessages, msg)
		msg.ID = fmt.Sprintf("%d", 1000+len(f.sentMessages))
		reply(msg)
	case "sendChatChecked":
		f.readReceipts = append(f.readReceipts, string(body))
		reply(map[string]any{})
	case "react":
		f.reactions = append(f.reactions, "react:"+string(body))
		reply(map[string]any{})
	case "cancelReaction":
		f.reactions = append(f.reactions, "cancel:"+string(body))
		reply(map[string]any{})
	case "unsendMessage":
		f.unsent = append(f.unsent, string(body))
		reply(map[string]any{})
	case "acquireEncryptedAccessToken":
		reply("3600\x1eobs-enc-token")
	case "issueChannelToken":
		reply(map[string]any{"channelAccessToken": "chan-tok-1"})
	case "determineMediaMessageFlow":
		reply(line.MediaMessageFlowResponse{FlowMap: map[string]int{"1": 1, "14": 1}})
	default:
		reply(map[string]any{})
	}
}

func (f *fakeLINEServer) handleOBS(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method == http.MethodPost {
		data, _ := io.ReadAll(r.Body)
		oid := "obs-oid-1"
		f.obsUploads[oid] = data
		w.Header().Set("x-obs-oid", oid)
		w.WriteHeader(http.StatusCreated)
		return
	}
	if r.Method == http.MethodGet {
		if strings.HasSuffix(r.URL.Path, "/object_info.obs") {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"exist"}`))
			return
		}
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		oid := ""
		if len(parts) >= 4 {
			oid = parts[3]
		}
		data, ok := f.obsDownloads[oid]
		if !ok {
			http.Error(w, "OBS 404: "+r.URL.Path, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
		return
	}
	http.Error(w, "bad OBS method", http.StatusMethodNotAllowed)
}

func newE2EApp(t *testing.T, srv *fakeLINEServer) (*App, *bytes.Buffer, *bytes.Buffer, *e2eStore) {
	t.Helper()
	target, err := url.Parse(srv.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	httpClient := &http.Client{
		Transport: &rewriteTransport{target: target, base: srv.srv.Client().Transport},
	}
	store := &e2eStore{state: &session.State{
		MID:          "u-self",
		AccessToken:  "tok-1",
		RefreshToken: "ref-1",
		NoE2EE:       true,
	}}
	mgr := session.NewManager(store)
	mgr.NewClient = func(token string) session.API {
		c := line.NewClient(token)
		c.HTTPClient = httpClient
		c.OBSClient = httpClient
		return c
	}
	var out, errOut bytes.Buffer
	app := &App{
		Context:      context.Background(),
		In:           strings.NewReader(""),
		Out:          &out,
		Err:          &errOut,
		Version:      "test-e2e",
		Distribution: "source",
		Manager:      mgr,
		Lock:         func() (func(), error) { return func() {}, nil },
		Executable:   func() (string, error) { return "/usr/local/bin/line", nil },
		LoadKeys:     func(map[string]string) error { return nil },
	}
	return app, &out, &errOut, store
}

func runCLI(t *testing.T, app *App, out, errOut *bytes.Buffer, args ...string) error {
	t.Helper()
	out.Reset()
	errOut.Reset()
	return app.Run(args)
}

func TestE2ECoreUserFlows(t *testing.T) {
	srv := newFakeLINEServer(t)
	app, out, errOut, store := newE2EApp(t, srv)

	t.Run("whoami_escapes_terminal_controls_and_json_works", func(t *testing.T) {
		if err := runCLI(t, app, out, errOut, "whoami"); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "\x1b") || !strings.Contains(out.String(), "Self") {
			t.Fatalf("unexpected whoami output: %q", out.String())
		}
		if err := runCLI(t, app, out, errOut, "whoami", "--json"); err != nil {
			t.Fatal(err)
		}
		var prof line.Profile
		if err := json.Unmarshal(out.Bytes(), &prof); err != nil || prof.Mid != "u-self" {
			t.Fatalf("bad whoami json: %v %q", err, out.String())
		}
	})

	t.Run("chats_and_messages_never_send_read_receipts", func(t *testing.T) {
		if err := runCLI(t, app, out, errOut, "chats", "--unread", "--json"); err != nil {
			t.Fatal(err)
		}
		var chats []Chat
		if err := json.Unmarshal(out.Bytes(), &chats); err != nil || len(chats) != 1 || chats[0].ID != "u-alice" {
			t.Fatalf("unexpected chats: %v %q", err, out.String())
		}

		if err := runCLI(t, app, out, errOut, "messages", "Alice", "--json"); err != nil {
			t.Fatal(err)
		}
		var msgs []messaging.Message
		if err := json.Unmarshal(out.Bytes(), &msgs); err != nil || len(msgs) != 3 || msgs[0].Text != "hello from alice" {
			t.Fatalf("unexpected messages: %v %q", err, out.String())
		}
		if len(srv.readReceipts) != 0 {
			t.Fatalf("messages command sent read receipt: %v", srv.readReceipts)
		}
	})

	t.Run("send_text_stdin_file_image_and_require_e2ee", func(t *testing.T) {
		if err := runCLI(t, app, out, errOut, "send", "Alice", "--text", "hi there", "--json"); err != nil {
			t.Fatal(err)
		}
		var res messaging.SendResult
		if err := json.Unmarshal(out.Bytes(), &res); err != nil || res.ID == "" || res.Encrypted {
			t.Fatalf("unexpected send result: %v %q", err, out.String())
		}

		// --require-e2ee must fail when peer/session has no E2EE
		if err := runCLI(t, app, out, errOut, "send", "Alice", "--text", "secret", "--require-e2ee"); err == nil {
			t.Fatal("expected --require-e2ee to fail without E2EE")
		}

		// --stdin multiline
		app.In = strings.NewReader("line1\nline2\n")
		if err := runCLI(t, app, out, errOut, "send", "id:u-alice", "--stdin", "--reply-to", "101", "--json"); err != nil {
			t.Fatal(err)
		}
		app.In = strings.NewReader("")
		last := srv.sentMessages[len(srv.sentMessages)-1]
		if last.Text != "line1\nline2\n" || last.RelatedMessageID != "101" {
			t.Fatalf("unexpected stdin/reply message: %+v", last)
		}

		// --file upload + send
		tmpFile := filepath.Join(t.TempDir(), "note.txt")
		if err := os.WriteFile(tmpFile, []byte("hello file"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := runCLI(t, app, out, errOut, "send", "id:u-alice", "--file", tmpFile, "--json"); err != nil {
			t.Fatal(err)
		}
		if len(srv.obsUploads) == 0 {
			t.Fatal("expected OBS upload for --file")
		}
	})

	t.Run("read_react_unsend_and_download", func(t *testing.T) {
		if err := runCLI(t, app, out, errOut, "read", "id:u-alice", "--message", "101", "--json"); err != nil {
			t.Fatal(err)
		}
		if len(srv.readReceipts) != 1 {
			t.Fatalf("expected 1 read receipt, got %d", len(srv.readReceipts))
		}

		if err := runCLI(t, app, out, errOut, "react", "id:u-alice", "--message", "101", "--reaction", "love", "--json"); err != nil {
			t.Fatal(err)
		}
		if err := runCLI(t, app, out, errOut, "react", "id:u-alice", "--message", "101", "--remove", "--json"); err != nil {
			t.Fatal(err)
		}
		if err := runCLI(t, app, out, errOut, "unsend", "id:u-alice", "--message", "1001", "--json"); err != nil {
			t.Fatal(err)
		}
		if len(srv.reactions) != 2 || len(srv.unsent) != 1 {
			t.Fatalf("unexpected reactions=%v unsent=%v", srv.reactions, srv.unsent)
		}

		dlPath := filepath.Join(t.TempDir(), "img.png")
		if err := runCLI(t, app, out, errOut, "download", "id:u-alice", "--message", "102", "--output", dlPath, "--json"); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(dlPath)
		if err != nil || !bytes.Equal(got, srv.obsDownloads["102"]) {
			t.Fatalf("downloaded mismatch: err=%v len=%d", err, len(got))
		}
	})

	t.Run("contacts_members_invites_and_doctor", func(t *testing.T) {
		if err := runCLI(t, app, out, errOut, "contacts", "--search", "alice", "--json"); err != nil {
			t.Fatal(err)
		}
		var contacts []line.Contact
		if err := json.Unmarshal(out.Bytes(), &contacts); err != nil || len(contacts) != 1 || contacts[0].Mid != "u-alice" {
			t.Fatalf("unexpected contacts: %v %q", err, out.String())
		}

		if err := runCLI(t, app, out, errOut, "members", "id:c-group", "--json"); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "u-alice") {
			t.Fatalf("missing member in %q", out.String())
		}

		if err := runCLI(t, app, out, errOut, "invites", "--json"); err != nil {
			t.Fatal(err)
		}
		inviteID := "c" + strings.Repeat("a", 32)
		if err := runCLI(t, app, out, errOut, "invites", "accept", inviteID, "--json"); err != nil {
			t.Fatal(err)
		}
		if err := runCLI(t, app, out, errOut, "invites", "reject", inviteID, "--json"); err != nil {
			t.Fatal(err)
		}
		if len(srv.acceptedInv) != 1 || len(srv.rejectedInv) != 1 {
			t.Fatalf("invites not recorded: acc=%d rej=%d", len(srv.acceptedInv), len(srv.rejectedInv))
		}

		if err := runCLI(t, app, out, errOut, "doctor", "--offline", "--json"); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("token_refresh_retries_reads_but_never_mutations", func(t *testing.T) {
		srv.forceAuthMethod = "getProfile"
		if err := runCLI(t, app, out, errOut, "whoami", "--json"); err != nil {
			t.Fatalf("expected read to recover after refresh: %v", err)
		}
		if srv.refreshCalls != 1 {
			t.Fatalf("expected 1 refresh, got %d", srv.refreshCalls)
		}

		sentBefore := len(srv.sentMessages)
		srv.forceAuthMethod = "sendMessage"
		if err := runCLI(t, app, out, errOut, "send", "id:u-alice", "--text", "once"); err == nil {
			t.Fatal("expected mutation not to auto-retry on auth error")
		}
		if len(srv.sentMessages) != sentBefore {
			t.Fatal("mutation retried")
		}
	})

	t.Run("read_only_and_logout", func(t *testing.T) {
		callsBefore := len(srv.calls)
		err := runCLI(t, app, out, errOut, "--read-only", "--error-format", "json", "send", "id:u-alice", "--text", "blocked")
		if err == nil || len(srv.calls) != callsBefore {
			t.Fatalf("read-only should block before RPC: err=%v", err)
		}
		var me *MachineError
		if !errors.As(err, &me) {
			t.Fatalf("expected machineError, got %T", err)
		}

		if err := runCLI(t, app, out, errOut, "logout"); err != nil {
			t.Fatal(err)
		}
		if srv.logoutCalls != 1 {
			t.Fatalf("expected remote logout, got %d", srv.logoutCalls)
		}
		if _, err := store.Load(); !errors.Is(err, session.ErrNotFound) {
			t.Fatalf("expected session deleted, got %v", err)
		}
	})
}
