package tui

import (
	"context"
	"fmt"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/kongesque/line-cli/internal/backend"
)

func newBenchmarkModel(width, height int) *AppModel {
	m := NewAppModel(context.Background(), nil)
	m.width = width
	m.height = height
	m.modal = ModalNone
	m.connection = backend.ConnectionOnline

	now := time.Unix(1700000000, 0)
	chats := make([]backend.Chat, 123)
	for i := range chats {
		id := fmt.Sprintf("chat_%03d", i)
		chats[i] = backend.Chat{
			ID:            id,
			Title:         fmt.Sprintf("Synthetic Chat %03d", i),
			Kind:          backend.ChatDirect,
			LastMessage:   fmt.Sprintf("Last preview line for chat %03d", i),
			LastMessageAt: now.Add(-time.Duration(i) * time.Minute).UnixMilli(),
			UnreadCount:   i % 4,
			UnreadKnown:   true,
			AccentColorID: int32(i % 7),
		}
	}
	m.chats = chats
	m.chatsLoaded = true
	m.activeChatID = chats[0].ID

	msgs := make([]backend.Message, 200)
	for i := range msgs {
		senderIdx := i % 5
		msgs[i] = backend.Message{
			ID:             fmt.Sprintf("msg_%03d", i),
			ChatID:         chats[0].ID,
			SenderMID:      fmt.Sprintf("u_%d", senderIdx),
			SenderName:     fmt.Sprintf("Sender %d", senderIdx),
			SenderAccentID: int32(senderIdx),
			IsOutgoing:     senderIdx == 0,
			SentAt:         now.Add(time.Duration(i) * time.Minute),
			Kind:           "text",
			Text:           fmt.Sprintf("Message %03d: quick brown fox jumps over the lazy dog in a synthetic benchmark conversation.", i),
			Encrypted:      i%2 == 0,
		}
	}
	m.messages[chats[0].ID] = msgs
	m.msgFocusIdx = len(msgs) - 1
	m.focus = FocusConversation
	return m
}

func BenchmarkView_160x45(b *testing.B) {
	m := newBenchmarkModel(160, 45)
	// Warm up any initial state (like WindowSizeMsg)
	m.Update(tea.WindowSizeMsg{Width: 160, Height: 45})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = m.View()
	}
}

func BenchmarkView_80x24(b *testing.B) {
	m := newBenchmarkModel(80, 24)
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = m.View()
	}
}
