package backend

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// HistoryStore persists resolved contact names and per-chat message history
// locally so messages seen or sent since login survive across TUI restarts
// even after LINE's server-side retention window expires.
type HistoryStore struct {
	mu      sync.Mutex
	baseDir string
}

// NewHistoryStore returns a HistoryStore rooted at baseDir.
// If baseDir is empty, persistence is disabled (all operations are no-ops).
func NewHistoryStore(baseDir string) *HistoryStore {
	return &HistoryStore{baseDir: baseDir}
}

// DefaultHistoryDir returns the default directory for local TUI history
// alongside FileStore's session.json: <state_dir>/history.
func DefaultHistoryDir() (string, error) {
	if override := os.Getenv("LINE_TUI_STATE"); override != "" {
		abs, err := filepath.Abs(override)
		if err != nil {
			return "", err
		}
		return filepath.Join(filepath.Dir(abs), "history"), nil
	}
	stateHome := os.Getenv("XDG_STATE_HOME")
	if stateHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		stateHome = filepath.Join(home, ".local", "state")
	}
	return filepath.Abs(filepath.Join(stateHome, "line-tui", "history"))
}

func isSafeStoreID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func (hs *HistoryStore) accountDir(selfMID string) (string, bool) {
	if hs == nil || hs.baseDir == "" || !isSafeStoreID(selfMID) {
		return "", false
	}
	return filepath.Join(hs.baseDir, selfMID), true
}

func (hs *HistoryStore) chatPath(selfMID, chatID string) (string, bool) {
	dir, ok := hs.accountDir(selfMID)
	if !ok || !isSafeStoreID(chatID) {
		return "", false
	}
	return filepath.Join(dir, "chats", chatID+".json"), true
}

func (hs *HistoryStore) namesPath(selfMID string) (string, bool) {
	dir, ok := hs.accountDir(selfMID)
	if !ok {
		return "", false
	}
	return filepath.Join(dir, "names.json"), true
}

func writePrivateJSON(path string, v any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, path)
}

// LoadNames returns cached MID -> DisplayName mappings for selfMID.
func (hs *HistoryStore) LoadNames(selfMID string) map[string]string {
	path, ok := hs.namesPath(selfMID)
	if !ok {
		return nil
	}
	hs.mu.Lock()
	defer hs.mu.Unlock()

	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var names map[string]string
	if err := json.Unmarshal(data, &names); err != nil {
		return nil
	}
	return names
}

// SaveNames merges the provided names into the persisted names cache.
func (hs *HistoryStore) SaveNames(selfMID string, names map[string]string) {
	path, ok := hs.namesPath(selfMID)
	if !ok || len(names) == 0 {
		return
	}
	hs.mu.Lock()
	defer hs.mu.Unlock()

	merged := make(map[string]string)
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &merged)
	}
	changed := false
	for k, v := range names {
		if k != "" && v != "" && merged[k] != v {
			merged[k] = v
			changed = true
		}
	}
	if !changed {
		return
	}
	_ = writePrivateJSON(path, merged)
}

// LoadMessages returns all persisted messages for chatID sorted oldest -> newest.
func (hs *HistoryStore) LoadMessages(selfMID, chatID string) []Message {
	path, ok := hs.chatPath(selfMID, chatID)
	if !ok {
		return nil
	}
	hs.mu.Lock()
	defer hs.mu.Unlock()
	return readMessagesLocked(path)
}

func readMessagesLocked(path string) []Message {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var msgs []Message
	if err := json.Unmarshal(data, &msgs); err != nil {
		return nil
	}
	sortMessagesChrono(msgs)
	return msgs
}

// UpsertMessages merges msgs into chatID's local history and returns the
// full sorted message list (oldest -> newest).
func (hs *HistoryStore) UpsertMessages(selfMID, chatID string, msgs []Message) []Message {
	path, ok := hs.chatPath(selfMID, chatID)
	if !ok {
		out := append([]Message(nil), msgs...)
		sortMessagesChrono(out)
		return out
	}
	hs.mu.Lock()
	defer hs.mu.Unlock()

	existing := readMessagesLocked(path)
	byID := make(map[string]int, len(existing)+len(msgs))
	for i, m := range existing {
		if m.ID != "" {
			byID[m.ID] = i
		}
	}
	changed := false
	for _, m := range msgs {
		if m.ID == "" || strings.HasPrefix(m.ID, "local-") {
			continue
		}
		if idx, exists := byID[m.ID]; exists {
			cur := existing[idx]
			if m.SenderName == "" && cur.SenderName != "" {
				m.SenderName = cur.SenderName
			}
			if !messagesEqual(cur, m) {
				existing[idx] = m
				changed = true
			}
		} else {
			byID[m.ID] = len(existing)
			existing = append(existing, m)
			changed = true
		}
	}
	sortMessagesChrono(existing)
	if changed {
		_ = writePrivateJSON(path, existing)
	}
	return existing
}

// DeleteMessage removes a message (e.g. after unsend) from chatID's local history.
func (hs *HistoryStore) DeleteMessage(selfMID, chatID, messageID string) {
	path, ok := hs.chatPath(selfMID, chatID)
	if !ok || messageID == "" {
		return
	}
	hs.mu.Lock()
	defer hs.mu.Unlock()

	existing := readMessagesLocked(path)
	if len(existing) == 0 {
		return
	}
	filtered := existing[:0]
	removed := false
	for _, m := range existing {
		if m.ID == messageID {
			removed = true
			continue
		}
		filtered = append(filtered, m)
	}
	if removed {
		_ = writePrivateJSON(path, filtered)
	}
}

func sortMessagesChrono(msgs []Message) {
	sort.SliceStable(msgs, func(i, j int) bool {
		if !msgs[i].SentAt.Equal(msgs[j].SentAt) {
			return msgs[i].SentAt.Before(msgs[j].SentAt)
		}
		return msgs[i].ID < msgs[j].ID
	})
}

func messagesEqual(a, b Message) bool {
	if a.ID != b.ID || a.SenderName != b.SenderName || a.Text != b.Text ||
		a.Status != b.Status || a.Error != b.Error || a.Kind != b.Kind ||
		a.StickerPackageID != b.StickerPackageID || a.StickerID != b.StickerID ||
		a.ReplyToID != b.ReplyToID || len(a.Reactions) != len(b.Reactions) {
		return false
	}
	for i := range a.Reactions {
		if a.Reactions[i] != b.Reactions[i] {
			return false
		}
	}
	return true
}
