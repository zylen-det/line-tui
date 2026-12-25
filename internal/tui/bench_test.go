package tui

import (
	"context"
	"fmt"
	"image/color"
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

func BenchmarkView_WithImages_160x45(b *testing.B) {
	m := newBenchmarkModel(160, 45)
	m.imageProtocol = ProtoHalfblocks
	chatID := m.activeChatID
	msgs := m.messages[chatID]
	pngBytes := syntheticPNG(48, 32, color.RGBA{R: 180, G: 80, B: 60, A: 255}, color.RGBA{R: 40, G: 120, B: 200, A: 255})
	single, album, sw, sh, err := decodeAndRenderThumbnails(pngBytes, ProtoHalfblocks, QualityBalanced, 0, 0)
	if err != nil {
		b.Fatal(err)
	}
	now := time.Unix(1700005000, 0)
	for i := len(msgs) - 6; i < len(msgs)-1; i++ {
		msgs[i].Kind = "image"
		msgs[i].Text = "[Photo]"
		msgs[i].SenderMID = "u_album"
		msgs[i].SenderName = "Album Sender"
		msgs[i].SentAt = now.Add(time.Duration(i) * time.Second)
		m.storeThumbResult(thumbLoadedMsg{
			chatID: chatID,
			msgID:  msgs[i].ID,
			single: single,
			album:  album,
			srcW:   sw,
			srcH:   sh,
		})
	}
	m.Update(tea.WindowSizeMsg{Width: 160, Height: 45})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = m.View()
	}
}
