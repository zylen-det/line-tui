package backend

import (
	"hash/fnv"
	"time"
)

type ConnectionState uint8

const (
	ConnectionConnecting ConnectionState = iota
	ConnectionOnline
	ConnectionReconnecting
	ConnectionOffline
)

type ChatKind uint8

const (
	ChatDirect ChatKind = iota
	ChatGroup
	ChatRoom
)

type Chat struct {
	ID            string
	Kind          ChatKind
	Title         string
	LastMessage   string
	LastMessageAt int64 // milliseconds since epoch
	UnreadCount   int
	UnreadKnown   bool
	IsActive      bool
	AccentColorID int32
	AvatarPath    string
}

type SendState uint8

const (
	SendNone SendState = iota
	SendPending
	SendSucceeded
	SendFailed
)

type Reaction struct {
	Type   int
	Emoji  string
	Name   string
	Count  int
	Chosen bool
}

type Message struct {
	ID               string
	ChatID           string
	SenderMID        string
	SenderName       string
	SenderAccentID   int32
	IsOutgoing       bool
	SentAt           time.Time
	Kind             string // text, image, video, audio, sticker, file, contact, location, post_notification, rich, flex, unreadable, unsupported
	Text             string
	FileName         string
	FileSize         int64
	StickerPackageID string
	StickerID        string
	ReplyToID        string
	Encrypted        bool
	Status           string
	Error            string
	SendState        SendState
	Reactions        []Reaction
}

type Member struct {
	MID       string
	Name      string
	IsCurrent bool
}

type ChatDetails struct {
	Chat     Chat
	Members  []Member
	Invitees []Member
}

type Contact struct {
	MID  string
	Name string
}

type Invitation struct {
	ChatID string
	Title  string
}

type UserProfile struct {
	MID           string
	DisplayName   string
	OriginalName  string
	StatusMessage string
	AvatarPath    string
	IsSelf        bool
}

type HistoryPage struct {
	Messages   []Message
	NextCursor string
	Exhausted  bool
}

type AuthState uint8

const (
	AuthUnknown AuthState = iota
	AuthChecking
	AuthRequired
	AuthQRWaiting
	AuthQRScanned
	AuthQRPIN
	AuthEmailPassword
	AuthEmailPIN
	AuthReady
	AuthError
)

type AuthEvent struct {
	State   AuthState
	QRURL   string
	PIN     string
	Attempt int
	Message string
	Err     error
}

type WatchEvent struct {
	Kind       string // message, resync_required, operation, connection, error
	ChatID     string
	Message    *Message
	Revision   string
	Connection ConnectionState
	Err        error
}

// AccentIDForMID returns a deterministic 0..6 palette index for a LINE MID.
func AccentIDForMID(mid string) int32 {
	if mid == "" {
		return 0
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(mid))
	return int32(h.Sum32() % 7)
}
