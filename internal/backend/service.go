package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/zylen-det/line-tui/internal/events"
	"github.com/zylen-det/line-tui/internal/messaging"
	"github.com/zylen-det/line-tui/internal/session"
	"github.com/zylen-det/line-tui/pkg/line"
)

// Service is the domain-facing boundary between the TUI and LINE protocol/session core.
type Service interface {
	HasSession(ctx context.Context) (ok bool, mid string, name string, err error)
	StartQRLogin(ctx context.Context, emit func(AuthEvent)) error
	LoginEmail(ctx context.Context, email, password string, requirePIN bool, emit func(AuthEvent)) error
	ListChats(ctx context.Context, includeInactive bool) ([]Chat, error)
	LoadHistory(ctx context.Context, chatID string, limit int) ([]Message, error)
	LoadHistoryPage(ctx context.Context, chatID string, limit int, cursor string) (*HistoryPage, error)
	LoadDetails(ctx context.Context, chatID string) (*ChatDetails, error)
	LoadUserProfile(ctx context.Context, mid string) (*UserProfile, error)
	ListContacts(ctx context.Context) ([]Contact, error)
	ListInvites(ctx context.Context) ([]Invitation, error)
	AcceptInvite(ctx context.Context, chatID string) error
	RejectInvite(ctx context.Context, chatID string) error
	SendText(ctx context.Context, chatID, text, replyToID string) (*Message, error)
	SendFile(ctx context.Context, chatID, filePath, replyToID string) (*Message, error)
	SendSticker(ctx context.Context, chatID, packageID, stickerID, replyToID string) (*Message, error)
	React(ctx context.Context, chatID, messageID, reaction string, remove bool) error
	Unsend(ctx context.Context, chatID, messageID string) error
	MarkRead(ctx context.Context, chatID, messageID string) error
	DownloadFile(ctx context.Context, chatID, messageID, destDir string) (string, error)
	DownloadThumbnail(ctx context.Context, chatID, messageID string) ([]byte, error)
	DownloadSticker(ctx context.Context, packageID, stickerID string) ([]byte, error)
	DownloadAvatar(ctx context.Context, avatarPath string) ([]byte, error)
	RunWatcher(ctx context.Context, emit func(WatchEvent)) error
}

type LineService struct {
	manager      *session.Manager
	lockFn       func() (func(), error)
	historyStore *HistoryStore

	namesMu sync.RWMutex
	names   map[string]string
	selfMID string
}

func NewLineService(manager *session.Manager, lockFn func() (func(), error)) *LineService {
	if lockFn == nil {
		lockFn = session.Lock
	}
	manager.LoginTransport = line.TransportLEGY
	return &LineService{
		manager: manager,
		lockFn:  lockFn,
		names:   make(map[string]string),
	}
}

// SetHistoryStore attaches a local HistoryStore for persisting messages and
// resolved contact names across restarts.
func (s *LineService) SetHistoryStore(hs *HistoryStore) {
	s.historyStore = hs
}

func (s *LineService) setSelfMID(mid string) {
	if mid == "" {
		return
	}
	var cached map[string]string
	if s.historyStore != nil {
		cached = s.historyStore.LoadNames(mid)
	}
	s.namesMu.Lock()
	s.selfMID = mid
	for k, v := range cached {
		if k != "" && v != "" && s.names[k] == "" {
			s.names[k] = v
		}
	}
	s.namesMu.Unlock()
}

func (s *LineService) withLock(ctx context.Context, fn func() error) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		unlock, err := s.lockFn()
		if errors.Is(err, session.ErrBusy) {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(100 * time.Millisecond):
				continue
			}
		}
		if err != nil {
			return err
		}
		defer unlock()
		return fn()
	}
}

func (s *LineService) HasSession(ctx context.Context) (bool, string, string, error) {
	var ok bool
	var mid, name string
	err := s.withLock(ctx, func() error {
		st, err := s.manager.Store.Load()
		if errors.Is(err, session.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if st == nil || st.Invalidated || st.AccessToken == "" {
			return nil
		}
		if err := session.ValidateTransport(st); err != nil {
			return err
		}
		ok = true
		mid = st.MID
		name = st.Email
		s.setSelfMID(st.MID)
		return nil
	})
	return ok, mid, name, err
}

func (s *LineService) StartQRLogin(ctx context.Context, emit func(AuthEvent)) error {
	return s.withLock(ctx, func() error {
		s.manager.LoginTransport = line.TransportLEGY
		snapshot, err := s.manager.PrepareLogin(ctx)
		if err != nil {
			return err
		}
		if err := s.manager.CheckLogin(ctx, snapshot); err != nil {
			return err
		}
		profile, err := s.manager.LoginQR(ctx, func(ev session.QRLoginEvent) error {
			switch ev.Kind {
			case session.QRLoginCode:
				emit(AuthEvent{State: AuthQRWaiting, QRURL: ev.URL, Attempt: ev.Attempt})
			case session.QRLoginExpired:
				emit(AuthEvent{State: AuthQRWaiting, Message: "QR code expired, refreshing...", Attempt: ev.Attempt})
			case session.QRLoginScanned:
				emit(AuthEvent{State: AuthQRScanned, Message: "QR scanned! Confirm on your phone..."})
			case session.QRLoginPIN:
				emit(AuthEvent{State: AuthQRPIN, PIN: ev.PIN, Message: "Enter this PIN on your phone"})
			case session.QRLoginPhoneAccepted:
				emit(AuthEvent{State: AuthQRScanned, Message: "Phone accepted, finishing sign-in..."})
			case session.QRLoginApproved:
				emit(AuthEvent{State: AuthQRScanned, Message: "Approved, saving session..."})
			}
			return nil
		})
		if err != nil {
			return err
		}
		if profile == nil {
			return errors.New("QR login returned no completed profile")
		}
		s.setSelfMID(profile.Mid)
		s.namesMu.Lock()
		if profile.DisplayName != "" {
			s.names[profile.Mid] = sanitizeText(profile.DisplayName)
		}
		s.namesMu.Unlock()
		emit(AuthEvent{State: AuthReady, Message: "Signed in as " + sanitizeText(profile.DisplayName)})
		return nil
	})
}

func (s *LineService) LoginEmail(ctx context.Context, email, password string, requirePIN bool, emit func(AuthEvent)) error {
	return s.withLock(ctx, func() error {
		s.manager.LoginTransport = line.TransportLEGY
		snapshot, err := s.manager.PrepareLogin(ctx)
		if err != nil {
			return err
		}
		if err := s.manager.CheckLogin(ctx, snapshot); err != nil {
			return err
		}
		profile, err := s.manager.EmailLoginContext(ctx, email, password, session.EmailLoginOptions{RequirePIN: requirePIN}, func(pin string, isCert bool) error {
			msg := "Enter this PIN on your phone to confirm sign-in"
			if isCert {
				msg = "Confirm sign-in on your phone"
			}
			emit(AuthEvent{State: AuthEmailPIN, PIN: pin, Message: msg})
			return nil
		})
		if err != nil {
			return err
		}
		if profile == nil {
			return errors.New("email login returned no completed profile")
		}
		s.setSelfMID(profile.Mid)
		s.namesMu.Lock()
		if profile.DisplayName != "" {
			s.names[profile.Mid] = sanitizeText(profile.DisplayName)
		}
		s.namesMu.Unlock()
		emit(AuthEvent{State: AuthReady, Message: "Signed in as " + sanitizeText(profile.DisplayName)})
		return nil
	})
}

func (s *LineService) ListChats(ctx context.Context, includeInactive bool) ([]Chat, error) {
	var chats []Chat
	err := s.withLock(ctx, func() error {
		if st, err := s.manager.Store.Load(); err == nil && st != nil {
			s.namesMu.Lock()
			s.selfMID = st.MID
			s.namesMu.Unlock()
		}
		mc, _ := messaging.New(s.manager)
		seen := make(map[string]bool)
		cursors := make(map[string]bool)
		opts := line.MessageBoxesOptions{
			MessageBoxCountLimit:           100,
			WithUnreadCount:                true,
			ActiveOnly:                     !includeInactive,
			LastMessagesPerMessageBoxCount: 1,
		}
		for {
			var resp *line.MessageBoxesResponse
			if err := s.manager.DoContext(ctx, func(api session.API) (err error) {
				resp, err = api.GetMessageBoxesContext(ctx, opts)
				return
			}); err != nil {
				return err
			}
			if resp == nil {
				return errors.New("LINE returned an empty chat response")
			}
			for _, box := range resp.MessageBoxes {
				if seen[box.ID] {
					continue
				}
				seen[box.ID] = true
				var updatedAt int64
				if box.LastDeliveredMessageID != nil {
					updatedAt, _ = box.LastDeliveredMessageID.DeliveredTime.Int64()
				}
				var preview string
				for _, m := range box.LastMessages {
					ts, _ := m.CreatedTime.Int64()
					updatedAt = max(updatedAt, ts)
					if preview == "" {
						if mc != nil && m.Text == "" && len(m.Chunks) > 0 {
							preview = summarizeDecodedMessage(mc.DecodeContext(ctx, box.ID, &m), &m)
						} else {
							preview = summarizeRawMessage(&m)
						}
					}
				}
				unread := 0
				unreadKnown := box.UnreadCount != ""
				if unreadKnown {
					if n, err := box.UnreadCount.Int64(); err == nil && n > 0 {
						unread = int(n)
					}
				}
				chats = append(chats, Chat{
					ID:            box.ID,
					Kind:          chatKindFromID(box.ID),
					LastMessage:   preview,
					LastMessageAt: updatedAt,
					UnreadCount:   unread,
					UnreadKnown:   unreadKnown,
					IsActive:      true,
					AccentColorID: AccentIDForMID(box.ID),
				})
			}
			if !resp.HasNext {
				break
			}
			if len(resp.MessageBoxes) == 0 {
				break
			}
			next := resp.MessageBoxes[len(resp.MessageBoxes)-1].ID
			if next == "" || cursors[next] {
				break
			}
			cursors[next] = true
			opts.MinChatID = next
		}
		if err := s.resolveChatNames(ctx, chats); err != nil {
			// Best-effort naming: keep going even if some names fail, unless auth failed.
			if line.IsAuthError(session.ProtocolError(err)) {
				return err
			}
		}
		sort.SliceStable(chats, func(i, j int) bool {
			return chats[i].LastMessageAt > chats[j].LastMessageAt
		})
		return nil
	})
	return chats, err
}

func (s *LineService) resolveChatNames(ctx context.Context, chats []Chat) error {
	var direct, groups, rooms []string
	for _, c := range chats {
		switch c.Kind {
		case ChatDirect:
			direct = append(direct, c.ID)
		case ChatRoom:
			rooms = append(rooms, c.ID)
		default:
			groups = append(groups, c.ID)
		}
	}
	names := make(map[string]string)
	avatarPaths := make(map[string]string)
	for start := 0; start < len(direct); start += 100 {
		batch := direct[start:min(start+100, len(direct))]
		var resp *line.ContactsResponse
		if err := s.manager.DoContext(ctx, func(api session.API) (err error) {
			resp, err = api.GetContactsV2Context(ctx, batch)
			return
		}); err != nil {
			return err
		}
		if resp != nil {
			for id, w := range resp.Contacts {
				if name := sanitizeText(w.Contact.EffectiveDisplayName()); name != "" {
					names[id] = name
				}
				if w.Contact.PicturePath != "" {
					avatarPaths[id] = w.Contact.PicturePath
				}
			}
		}
	}
	for _, id := range direct {
		if names[id] != "" {
			continue
		}
		var bp *line.BuddyProfile
		if err := s.manager.DoContext(ctx, func(api session.API) (err error) {
			bp, err = api.GetBuddyProfileContext(ctx, id)
			return
		}); err == nil && bp != nil && bp.DisplayName != "" {
			names[id] = sanitizeText(bp.DisplayName)
			if bp.PicturePath != "" && avatarPaths[id] == "" {
				avatarPaths[id] = bp.PicturePath
			}
		}
	}
	for start := 0; start < len(groups); start += 20 {
		batch := groups[start:min(start+20, len(groups))]
		var resp *line.GetChatsResponse
		if err := s.manager.DoContext(ctx, func(api session.API) (err error) {
			resp, err = api.GetChatsContext(ctx, batch, false, false)
			return
		}); err != nil {
			return err
		}
		if resp != nil {
			for _, ch := range resp.Chats {
				if name := sanitizeText(ch.ChatName); name != "" {
					names[ch.ChatMid] = name
				}
				if ch.PicturePath != "" {
					avatarPaths[ch.ChatMid] = ch.PicturePath
				}
			}
		}
	}
	if len(rooms) > 0 {
		for start := 0; start < len(rooms); start += 20 {
			batch := rooms[start:min(start+20, len(rooms))]
			var roomList []line.Room
			if err := s.manager.DoContext(ctx, func(api session.API) (err error) {
				roomList, err = api.GetRoomsV2Context(ctx, batch)
				return
			}); err != nil {
				return err
			}
			for i, r := range roomList {
				rid := r.Mid
				if rid == "" && len(roomList) == len(batch) {
					rid = batch[i]
				}
				var memberNames []string
				for _, c := range r.Contacts {
					if c.Mid != "" {
						if n := sanitizeText(c.EffectiveDisplayName()); n != "" {
							names[c.Mid] = n
							if c.Mid != s.getSelfMID() {
								memberNames = append(memberNames, n)
							}
						}
					}
				}
				if len(memberNames) > 0 {
					sort.Strings(memberNames)
					names[rid] = strings.Join(memberNames, ", ")
				}
			}
		}
	}

	s.namesMu.Lock()
	for k, v := range names {
		if v != "" {
			s.names[k] = v
		}
	}
	s.namesMu.Unlock()
	if s.historyStore != nil {
		s.historyStore.SaveNames(s.getSelfMID(), names)
	}

	for i := range chats {
		if n := names[chats[i].ID]; n != "" {
			chats[i].Title = n
		} else {
			chats[i].Title = chats[i].ID
		}
		if p := avatarPaths[chats[i].ID]; p != "" {
			chats[i].AvatarPath = p
		}
	}
	return nil
}

func (s *LineService) LoadHistory(ctx context.Context, chatID string, limit int) ([]Message, error) {
	page, err := s.LoadHistoryPage(ctx, chatID, limit, "")
	if err != nil {
		return nil, err
	}
	return page.Messages, nil
}

func (s *LineService) LoadHistoryPage(ctx context.Context, chatID string, limit int, cursor string) (*HistoryPage, error) {
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	if strings.HasPrefix(cursor, "local:") {
		return s.loadLocalHistoryPage(chatID, limit, strings.TrimPrefix(cursor, "local:")), nil
	}
	var pageOut *HistoryPage
	err := s.withLock(ctx, func() error {
		mc, err := messaging.New(s.manager)
		if err != nil {
			return err
		}
		var rawMsgs []messaging.Message
		var nextCursor string
		var exhausted bool

		hp, err := mc.HistoryPageContext(ctx, chatID, limit, cursor)
		if err != nil {
			// Some chats (e.g. system/OA notices) contain messages that fail
			// HistoryPageContext's strict peer-match check; fall back on initial load.
			if cursor == "" {
				fallback, fbErr := mc.HistoryContext(ctx, chatID, limit)
				if fbErr != nil {
					return err
				}
				rawMsgs = fallback
				exhausted = true
			} else {
				return err
			}
		} else {
			rawMsgs = hp.Messages
			nextCursor = hp.NextCursor
			exhausted = hp.Exhausted || hp.NextCursor == ""
			if (cursor == "" && len(rawMsgs) < limit) || (cursor != "" && len(rawMsgs) < min(limit, 99)) {
				exhausted = true
				nextCursor = ""
			}
		}

		out := make([]Message, 0, len(rawMsgs))
		var unknownMids []string
		seenUnknown := make(map[string]bool)
		for _, m := range rawMsgs {
			bm := s.convertMessage(chatID, m)
			if bm.SenderName == "" && bm.SenderMID != "" && !seenUnknown[bm.SenderMID] {
				seenUnknown[bm.SenderMID] = true
				unknownMids = append(unknownMids, bm.SenderMID)
			}
			out = append(out, bm)
		}
		if len(unknownMids) > 0 {
			s.lookupContactNames(ctx, unknownMids)
			for i := range out {
				if out[i].SenderName == "" {
					out[i].SenderName = s.lookupCachedName(out[i].SenderMID)
				}
			}
		}
		sortMessagesChrono(out)

		if s.historyStore != nil {
			all := s.historyStore.UpsertMessages(s.getSelfMID(), chatID, out)
			if cursor == "" {
				start := max(0, len(all)-limit)
				out = append([]Message(nil), all[start:]...)
				if exhausted && start > 0 && len(out) > 0 {
					nextCursor = "local:" + out[0].ID
					exhausted = false
				}
			} else if exhausted && len(out) > 0 {
				for i, m := range all {
					if m.ID == out[0].ID && i > 0 {
						nextCursor = "local:" + out[0].ID
						exhausted = false
						break
					}
				}
			}
		}

		pageOut = &HistoryPage{
			Messages:   out,
			NextCursor: nextCursor,
			Exhausted:  exhausted,
		}
		return nil
	})
	return pageOut, err
}

func (s *LineService) loadLocalHistoryPage(chatID string, limit int, anchorID string) *HistoryPage {
	if s.historyStore == nil || anchorID == "" {
		return &HistoryPage{Exhausted: true}
	}
	all := s.historyStore.LoadMessages(s.getSelfMID(), chatID)
	end := -1
	for i, m := range all {
		if m.ID == anchorID {
			end = i
			break
		}
	}
	if end <= 0 {
		return &HistoryPage{Exhausted: true}
	}
	start := max(0, end-limit)
	msgs := append([]Message(nil), all[start:end]...)
	var nextCursor string
	exhausted := true
	if start > 0 && len(msgs) > 0 {
		nextCursor = "local:" + msgs[0].ID
		exhausted = false
	}
	return &HistoryPage{
		Messages:   msgs,
		NextCursor: nextCursor,
		Exhausted:  exhausted,
	}
}

func (s *LineService) LoadDetails(ctx context.Context, chatID string) (*ChatDetails, error) {
	var details *ChatDetails
	err := s.withLock(ctx, func() error {
		self := s.getSelfMID()
		ch := Chat{
			ID:            chatID,
			Kind:          chatKindFromID(chatID),
			Title:         s.lookupCachedName(chatID),
			AccentColorID: AccentIDForMID(chatID),
		}
		var members []Member
		var invitees []Member
		switch ch.Kind {
		case ChatGroup:
			var resp *line.GetChatsResponse
			if err := s.manager.DoContext(ctx, func(api session.API) (err error) {
				resp, err = api.GetChatsContext(ctx, []string{chatID}, true, true)
				return
			}); err != nil {
				return err
			}
			if resp != nil && len(resp.Chats) > 0 {
				gc := resp.Chats[0]
				if gc.ChatName != "" {
					ch.Title = sanitizeText(gc.ChatName)
				}
				if gc.Extra.GroupExtra != nil {
					var mids, invMids, lookup []string
					for mid := range gc.Extra.GroupExtra.MemberMids {
						mids = append(mids, mid)
						lookup = append(lookup, mid)
					}
					for mid := range gc.Extra.GroupExtra.InviteeMids {
						invMids = append(invMids, mid)
						lookup = append(lookup, mid)
					}
					s.lookupContactNames(ctx, lookup)
					sort.Strings(mids)
					for _, mid := range mids {
						members = append(members, Member{
							MID:       mid,
							Name:      s.lookupCachedName(mid),
							IsCurrent: mid == self,
						})
					}
					sort.Strings(invMids)
					for _, mid := range invMids {
						invitees = append(invitees, Member{
							MID:       mid,
							Name:      s.lookupCachedName(mid),
							IsCurrent: mid == self,
						})
					}
				}
			}
		case ChatRoom:
			var rooms []line.Room
			if err := s.manager.DoContext(ctx, func(api session.API) (err error) {
				rooms, err = api.GetRoomsV2Context(ctx, []string{chatID})
				return
			}); err != nil {
				return err
			}
			if len(rooms) > 0 {
				r := rooms[0]
				for _, c := range r.Contacts {
					n := sanitizeText(c.EffectiveDisplayName())
					if n == "" {
						n = c.Mid
					}
					members = append(members, Member{
						MID:       c.Mid,
						Name:      n,
						IsCurrent: c.Mid == self,
					})
				}
			}
		default:
			s.lookupContactNames(ctx, []string{chatID})
			ch.Title = s.lookupCachedName(chatID)
			members = []Member{{MID: chatID, Name: ch.Title}}
		}
		details = &ChatDetails{Chat: ch, Members: members, Invitees: invitees}
		return nil
	})
	return details, err
}

func (s *LineService) LoadUserProfile(ctx context.Context, mid string) (*UserProfile, error) {
	var out *UserProfile
	err := s.withLock(ctx, func() error {
		self := s.getSelfMID()
		if mid == "" || mid == self {
			var p *line.Profile
			if err := s.manager.DoContext(ctx, func(api session.API) (err error) {
				p, err = api.GetProfileContext(ctx)
				return
			}); err != nil {
				return err
			}
			if p == nil {
				return errors.New("profile unavailable")
			}
			out = &UserProfile{
				MID:           p.Mid,
				DisplayName:   sanitizeText(p.DisplayName),
				StatusMessage: sanitizeText(p.StatusMessage),
				AvatarPath:    p.PicturePath,
				IsSelf:        true,
			}
			return nil
		}

		var resp *line.ContactsResponse
		if err := s.manager.DoContext(ctx, func(api session.API) (err error) {
			resp, err = api.GetContactsV2Context(ctx, []string{mid})
			return
		}); err == nil && resp != nil {
			if w, ok := resp.Contacts[mid]; ok {
				c := w.Contact
				dn := sanitizeText(c.EffectiveDisplayName())
				orig := sanitizeText(c.DisplayName)
				if dn == "" {
					dn = mid
				}
				if orig == dn {
					orig = ""
				}
				out = &UserProfile{
					MID:           mid,
					DisplayName:   dn,
					OriginalName:  orig,
					StatusMessage: sanitizeText(c.StatusMessage),
					AvatarPath:    c.PicturePath,
				}
				return nil
			}
		}

		var bp *line.BuddyProfile
		if err := s.manager.DoContext(ctx, func(api session.API) (err error) {
			bp, err = api.GetBuddyProfileContext(ctx, mid)
			return
		}); err == nil && bp != nil {
			dn := sanitizeText(bp.DisplayName)
			if dn == "" {
				dn = mid
			}
			out = &UserProfile{
				MID:         mid,
				DisplayName: dn,
				AvatarPath:  bp.PicturePath,
			}
			return nil
		}

		out = &UserProfile{
			MID:         mid,
			DisplayName: s.lookupCachedName(mid),
		}
		return nil
	})
	return out, err
}

func (s *LineService) ListContacts(ctx context.Context) ([]Contact, error) {
	var contacts []Contact
	err := s.withLock(ctx, func() error {
		var mids []string
		if err := s.manager.DoContext(ctx, func(api session.API) (err error) {
			mids, err = api.GetAllContactIdsContext(ctx)
			return
		}); err != nil {
			return err
		}
		if len(mids) == 0 {
			return nil
		}
		s.lookupContactNames(ctx, mids)
		contacts = make([]Contact, 0, len(mids))
		for _, mid := range mids {
			contacts = append(contacts, Contact{
				MID:  mid,
				Name: s.lookupCachedName(mid),
			})
		}
		sort.SliceStable(contacts, func(i, j int) bool {
			return strings.ToLower(contacts[i].Name) < strings.ToLower(contacts[j].Name)
		})
		return nil
	})
	return contacts, err
}

func (s *LineService) ListInvites(ctx context.Context) ([]Invitation, error) {
	var invites []Invitation
	err := s.withLock(ctx, func() error {
		mids, err := messaging.PendingInvitationsContext(ctx, s.manager)
		if err != nil {
			return err
		}
		if len(mids) == 0 {
			return nil
		}
		names := make(map[string]string)
		for start := 0; start < len(mids); start += 20 {
			batch := mids[start:min(start+20, len(mids))]
			var resp *line.GetChatsResponse
			if err := s.manager.DoContext(ctx, func(api session.API) (err error) {
				resp, err = api.GetChatsContext(ctx, batch, false, false)
				return
			}); err == nil && resp != nil {
				for _, ch := range resp.Chats {
					if n := sanitizeText(ch.ChatName); n != "" {
						names[ch.ChatMid] = n
					}
				}
			}
		}
		for _, id := range mids {
			title := names[id]
			if title == "" {
				title = id
			}
			invites = append(invites, Invitation{ChatID: id, Title: title})
		}
		return nil
	})
	return invites, err
}

func (s *LineService) AcceptInvite(ctx context.Context, chatID string) error {
	return s.withLock(ctx, func() error {
		_, err := messaging.AcceptInvitationContext(ctx, s.manager, chatID)
		return err
	})
}

func (s *LineService) RejectInvite(ctx context.Context, chatID string) error {
	return s.withLock(ctx, func() error {
		_, err := messaging.RejectInvitationContext(ctx, s.manager, chatID)
		return err
	})
}

func (s *LineService) SendText(ctx context.Context, chatID, text, replyToID string) (*Message, error) {
	var sent *Message
	err := s.withLock(ctx, func() error {
		mc, err := messaging.New(s.manager)
		if err != nil {
			return err
		}
		res, err := mc.SendMentionsWithOptionsContext(ctx, chatID, text, replyToID, nil, messaging.SendOptions{AllowPlaintext: true})
		if err != nil {
			return err
		}
		self := s.getSelfMID()
		sent = &Message{
			ID:             res.ID,
			ChatID:         chatID,
			SenderMID:      self,
			SenderName:     "You",
			SenderAccentID: AccentIDForMID(self),
			IsOutgoing:     true,
			SentAt:         time.Now(),
			Kind:           "text",
			Text:           text,
			ReplyToID:      replyToID,
			SendState:      SendSucceeded,
			Status:         "ok",
		}
		if s.historyStore != nil {
			s.historyStore.UpsertMessages(self, chatID, []Message{*sent})
		}
		return nil
	})
	return sent, err
}

func (s *LineService) SendFile(ctx context.Context, chatID, filePath, replyToID string) (*Message, error) {
	var sent *Message
	err := s.withLock(ctx, func() error {
		info, err := os.Stat(filePath)
		if err != nil {
			return err
		}
		if info.IsDir() {
			return errors.New("cannot send a directory")
		}
		if info.Size() > messaging.MaxAttachmentBytes {
			return fmt.Errorf("file exceeds 20 MiB limit (%d bytes)", info.Size())
		}
		data, err := os.ReadFile(filePath)
		if err != nil {
			return err
		}
		name := filepath.Base(filePath)
		att := messaging.Attachment{Name: name, Data: data}
		if err := att.Validate(); err != nil {
			return err
		}
		mc, err := messaging.New(s.manager)
		if err != nil {
			return err
		}
		self := s.getSelfMID()
		if isImageExt(name) {
			if prepared, imgErr := messaging.PrepareImage(ctx, att); imgErr == nil {
				res, err := mc.SendImageWithOptionsContext(ctx, chatID, *prepared, replyToID, messaging.SendOptions{AllowPlaintext: true})
				if err != nil {
					return err
				}
				sent = &Message{
					ID:             res.ID,
					ChatID:         chatID,
					SenderMID:      self,
					SenderName:     "You",
					SenderAccentID: AccentIDForMID(self),
					IsOutgoing:     true,
					SentAt:         time.Now(),
					Kind:           "image",
					FileName:       name,
					FileSize:       int64(len(data)),
					Text:           "[Photo]",
					ReplyToID:      replyToID,
					SendState:      SendSucceeded,
					Status:         "ok",
				}
				if s.historyStore != nil {
					s.historyStore.UpsertMessages(self, chatID, []Message{*sent})
				}
				return nil
			}
		}
		res, err := mc.SendFileWithOptionsContext(ctx, chatID, att, replyToID, messaging.SendOptions{AllowPlaintext: true})
		if err != nil {
			return err
		}
		sent = &Message{
			ID:             res.ID,
			ChatID:         chatID,
			SenderMID:      self,
			SenderName:     "You",
			SenderAccentID: AccentIDForMID(self),
			IsOutgoing:     true,
			SentAt:         time.Now(),
			Kind:           "file",
			FileName:       name,
			FileSize:       int64(len(data)),
			Text:           "[File: " + name + "]",
			ReplyToID:      replyToID,
			SendState:      SendSucceeded,
			Status:         "ok",
		}
		if s.historyStore != nil {
			s.historyStore.UpsertMessages(self, chatID, []Message{*sent})
		}
		return nil
	})
	return sent, err
}

func (s *LineService) SendSticker(ctx context.Context, chatID, packageID, stickerID, replyToID string) (*Message, error) {
	var sent *Message
	err := s.withLock(ctx, func() error {
		mc, err := messaging.New(s.manager)
		if err != nil {
			return err
		}
		res, err := mc.SendStickerContext(ctx, chatID, packageID, stickerID, replyToID)
		if err != nil {
			return err
		}
		self := s.getSelfMID()
		sent = &Message{
			ID:               res.ID,
			ChatID:           chatID,
			SenderMID:        self,
			SenderName:       "You",
			SenderAccentID:   AccentIDForMID(self),
			IsOutgoing:       true,
			SentAt:           time.Now(),
			Kind:             "sticker",
			Text:             "[Sticker]",
			StickerPackageID: packageID,
			StickerID:        stickerID,
			ReplyToID:        replyToID,
			SendState:        SendSucceeded,
			Status:           "ok",
		}
		if s.historyStore != nil {
			s.historyStore.UpsertMessages(self, chatID, []Message{*sent})
		}
		return nil
	})
	return sent, err
}

func (s *LineService) React(ctx context.Context, chatID, messageID, reaction string, remove bool) error {
	return s.withLock(ctx, func() error {
		mc, err := messaging.New(s.manager)
		if err != nil {
			return err
		}
		_, err = mc.ReactContext(ctx, chatID, messageID, reaction, remove)
		return err
	})
}

func (s *LineService) Unsend(ctx context.Context, chatID, messageID string) error {
	return s.withLock(ctx, func() error {
		mc, err := messaging.New(s.manager)
		if err != nil {
			return err
		}
		_, err = mc.UnsendContext(ctx, chatID, messageID)
		if err == nil && s.historyStore != nil {
			s.historyStore.DeleteMessage(s.getSelfMID(), chatID, messageID)
		}
		return err
	})
}

func (s *LineService) MarkRead(ctx context.Context, chatID, messageID string) error {
	return s.withLock(ctx, func() error {
		mc, err := messaging.New(s.manager)
		if err != nil {
			return err
		}
		_, err = mc.MarkReadContext(ctx, chatID, messageID)
		return err
	})
}

func (s *LineService) DownloadFile(ctx context.Context, chatID, messageID, destDir string) (string, error) {
	var outPath string
	err := s.withLock(ctx, func() error {
		mc, err := messaging.New(s.manager)
		if err != nil {
			return err
		}
		data, err := mc.DownloadFile(ctx, chatID, messageID)
		if err != nil {
			return err
		}
		if destDir == "" {
			destDir = os.TempDir()
		}
		if err := os.MkdirAll(destDir, 0o755); err != nil {
			return err
		}
		outPath = filepath.Join(destDir, fmt.Sprintf("line-%s.bin", messageID))
		return os.WriteFile(outPath, data, 0o600)
	})
	return outPath, err
}

// DownloadThumbnail fetches an image thumbnail into memory, preferring LINE's
// preview variant for unencrypted images and preserving full E2EE decryption
// for Letter Sealing images.
func (s *LineService) DownloadThumbnail(ctx context.Context, chatID, messageID string) ([]byte, error) {
	var data []byte
	err := s.withLock(ctx, func() error {
		mc, err := messaging.New(s.manager)
		if err != nil {
			return err
		}
		data, err = mc.DownloadFileWithOptions(ctx, chatID, messageID, messaging.DownloadOptions{Thumbnail: true})
		return err
	})
	return data, err
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// DownloadAvatar fetches a LINE user/group avatar preview from profile.line-scdn.net.
func (s *LineService) DownloadAvatar(ctx context.Context, avatarPath string) ([]byte, error) {
	if !strings.HasPrefix(avatarPath, "/") || strings.Contains(avatarPath, "..") || strings.ContainsAny(avatarPath, "?# \r\n") {
		return nil, errors.New("invalid avatar path")
	}
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	url := "https://profile.line-scdn.net" + avatarPath + "/preview"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("avatar CDN returned HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}
func (s *LineService) DownloadSticker(ctx context.Context, packageID, stickerID string) ([]byte, error) {
	if !isDigits(stickerID) {
		return nil, errors.New("invalid sticker ID")
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	url := fmt.Sprintf("https://stickershop.line-scdn.net/stickershop/v1/sticker/%s/android/sticker.png", stickerID)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("sticker CDN returned HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 5<<20))
}

func (s *LineService) RunWatcher(ctx context.Context, emit func(WatchEvent)) error {
	w := &events.Watcher{
		Manager: s.manager,
		Lock:    s.lockFn,
		Out:     io.Discard,
		Err:     io.Discard,
		OnStatus: func(online bool) {
			if online {
				emit(WatchEvent{Kind: "connection", Connection: ConnectionOnline})
			} else {
				emit(WatchEvent{Kind: "connection", Connection: ConnectionReconnecting})
			}
		},
		Emit: func(ctx context.Context, ev *events.Event) (bool, error) {
			if ev == nil {
				return false, nil
			}
			we := WatchEvent{
				Kind:       ev.Event,
				ChatID:     ev.ChatID,
				Revision:   ev.Revision,
				Connection: ConnectionOnline,
			}
			if ev.Message != nil {
				bm := s.convertMessage(ev.ChatID, *ev.Message)
				if bm.SenderName == "" && bm.SenderMID != "" {
					s.lookupContactNames(ctx, []string{bm.SenderMID})
					bm.SenderName = s.lookupCachedName(bm.SenderMID)
				}
				if s.historyStore != nil {
					s.historyStore.UpsertMessages(s.getSelfMID(), ev.ChatID, []Message{bm})
				}
				we.Message = &bm
			}
			emit(we)
			return true, nil
		},
	}
	emit(WatchEvent{Kind: "connection", Connection: ConnectionConnecting})
	err := w.Run(ctx)
	if err != nil && ctx.Err() == nil {
		emit(WatchEvent{Kind: "error", Connection: ConnectionOffline, Err: err})
	}
	return err
}

func (s *LineService) getSelfMID() string {
	s.namesMu.RLock()
	defer s.namesMu.RUnlock()
	return s.selfMID
}

func (s *LineService) cachedName(mid string) string {
	if mid == "" {
		return ""
	}
	if mid == s.getSelfMID() {
		return "You"
	}
	s.namesMu.RLock()
	n := s.names[mid]
	s.namesMu.RUnlock()
	return n
}

func (s *LineService) lookupCachedName(mid string) string {
	if n := s.cachedName(mid); n != "" {
		return n
	}
	return mid
}

func (s *LineService) lookupContactNames(ctx context.Context, mids []string) {
	var missing []string
	s.namesMu.RLock()
	for _, m := range mids {
		if m != "" && m != s.selfMID && s.names[m] == "" {
			missing = append(missing, m)
		}
	}
	s.namesMu.RUnlock()
	if len(missing) == 0 {
		return
	}
	for start := 0; start < len(missing); start += 100 {
		batch := missing[start:min(start+100, len(missing))]
		var resp *line.ContactsResponse
		if err := s.manager.DoContext(ctx, func(api session.API) (err error) {
			resp, err = api.GetContactsV2Context(ctx, batch)
			return
		}); err == nil && resp != nil {
			resolved := make(map[string]string)
			s.namesMu.Lock()
			for id, w := range resp.Contacts {
				if n := sanitizeText(w.Contact.EffectiveDisplayName()); n != "" {
					s.names[id] = n
					resolved[id] = n
				}
			}
			s.namesMu.Unlock()
			if s.historyStore != nil && len(resolved) > 0 {
				s.historyStore.SaveNames(s.getSelfMID(), resolved)
			}
		}
	}
}

func (s *LineService) convertMessage(chatID string, m messaging.Message) Message {
	tsMs, _ := m.CreatedTime.Int64()
	sentAt := time.UnixMilli(tsMs)
	if tsMs == 0 {
		sentAt = time.Now()
	}
	self := s.getSelfMID()
	isOut := self != "" && m.From == self
	senderName := s.cachedName(m.From)
	if isOut {
		senderName = "You"
	}
	kind := m.Content.Kind
	if kind == "" {
		kind = "text"
	}
	text := m.Text
	if text == "" && m.Content.Rich != nil && m.Content.Rich.AltText != "" {
		text = m.Content.Rich.AltText
	}
	if (m.Status == "decryption_failed" || m.Content.Status == "decryption_failed") && text == "" {
		kind = "unreadable"
		text = "[Unreadable E2EE message]"
	} else if text == "" {
		switch kind {
		case "image":
			text = "[Photo]"
		case "video":
			text = "[Video]"
		case "audio":
			text = "[Audio]"
		case "sticker":
			text = "[Sticker]"
		case "file":
			if m.FileName != "" {
				text = "[File: " + sanitizeText(m.FileName) + "]"
			} else {
				text = "[File]"
			}
		case "location":
			text = "[Location]"
		case "contact":
			text = "[Contact]"
		case "call":
			text = "[Call]"
		case "gift":
			text = "[Gift]"
		case "system":
			text = "[System notice]"
		case "unsupported":
			if m.ContentType != 0 {
				text = fmt.Sprintf("[Unsupported (type %d)]", m.ContentType)
			} else {
				text = "[Unsupported message]"
			}
		default:
			if kind != "" && kind != "text" {
				text = "[" + kind + "]"
			}
		}
	}
	var fileSize int64
	if m.Content.Attachment != nil && m.Content.Attachment.SizeBytes != nil {
		fileSize = *m.Content.Attachment.SizeBytes
	}

	var reactions []Reaction
	if len(m.Reactions) > 0 {
		counts := make(map[int]int)
		chosen := make(map[int]bool)
		for _, r := range m.Reactions {
			rt := r.ReactionType.PredefinedReactionType
			if rt == 0 {
				continue
			}
			counts[rt]++
			if r.FromUserMID == self {
				chosen[rt] = true
			}
		}
		for rt, count := range counts {
			emoji := line.PredefinedReactionEmoji[rt]
			if emoji == "" {
				emoji = "?"
			}
			reactions = append(reactions, Reaction{
				Type:   rt,
				Emoji:  emoji,
				Name:   line.PredefinedReactionName[rt],
				Count:  count,
				Chosen: chosen[rt],
			})
		}
		sort.Slice(reactions, func(i, j int) bool { return reactions[i].Type < reactions[j].Type })
	}

	var stickerPkgID, stickerID string
	if m.Content.Sticker != nil {
		stickerPkgID = m.Content.Sticker.PackageID
		stickerID = m.Content.Sticker.ID
	}

	return Message{
		ID:               m.ID,
		ChatID:           chatID,
		SenderMID:        m.From,
		SenderName:       senderName,
		SenderAccentID:   AccentIDForMID(m.From),
		IsOutgoing:       isOut,
		SentAt:           sentAt,
		Kind:             kind,
		Text:             sanitizeText(text),
		FileName:         sanitizeText(m.FileName),
		FileSize:         fileSize,
		StickerPackageID: stickerPkgID,
		StickerID:        stickerID,
		ReplyToID:        m.ReplyTo,
		Encrypted:        m.Encrypted,
		Status:           m.Status,
		Error:            m.Error,
		SendState:        SendNone,
		Reactions:        reactions,
	}
}

func chatKindFromID(id string) ChatKind {
	if id == "" {
		return ChatDirect
	}
	switch strings.ToLower(id[:1]) {
	case "c":
		return ChatGroup
	case "r":
		return ChatRoom
	default:
		return ChatDirect
	}
}

func isImageExt(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif":
		return true
	default:
		return false
	}
}

func summarizeDecodedMessage(decoded messaging.Message, raw *line.Message) string {
	if decoded.Text != "" {
		return sanitizeText(decoded.Text)
	}
	switch decoded.Content.Kind {
	case "image":
		return "[Photo]"
	case "video":
		return "[Video]"
	case "audio":
		return "[Audio]"
	case "sticker":
		return "[Sticker]"
	case "file":
		if decoded.FileName != "" {
			return "[File: " + sanitizeText(decoded.FileName) + "]"
		}
		return "[File]"
	case "location":
		return "[Location]"
	case "contact":
		return "[Contact]"
	case "call":
		return "[Call]"
	case "gift":
		return "[Gift]"
	case "system":
		return "[System notice]"
	}
	if decoded.Content.Rich != nil && decoded.Content.Rich.AltText != "" {
		return sanitizeText(decoded.Content.Rich.AltText)
	}
	return summarizeRawMessage(raw)
}

func summarizeRawMessage(m *line.Message) string {
	if m == nil {
		return ""
	}
	if m.Text != "" {
		return sanitizeText(m.Text)
	}
	switch m.ContentType {
	case 1:
		return "[Photo]"
	case 2:
		return "[Video]"
	case 3:
		return "[Audio]"
	case 6:
		return "[Call]"
	case 7:
		return "[Sticker]"
	case 12:
		return "[Gift]"
	case 14:
		if fn := m.ContentMetadata["FILE_NAME"]; fn != "" {
			return "[File: " + sanitizeText(fn) + "]"
		}
		return "[File]"
	case 15:
		return "[Location]"
	case 18:
		return "[System notice]"
	default:
		if alt := m.ContentMetadata["ALT_TEXT"]; alt != "" {
			return sanitizeText(alt)
		}
		if len(m.Chunks) > 0 {
			return "[Encrypted message]"
		}
		return ""
	}
}

func sanitizeText(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}
