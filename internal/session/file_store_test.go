package session

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/zylen-det/line-tui/pkg/line"
)

func TestFileStore_RoundTripAndPermissions(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	dir := filepath.Join(t.TempDir(), "state")
	path := filepath.Join(dir, "session.json")
	store := FileStore{Path: path}

	if err := store.Prepare(); err != nil {
		t.Fatalf("Prepare() failed: %v", err)
	}
	if _, err := store.Load(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Load() on missing file = %v, want ErrNotFound", err)
	}

	want := &State{
		Version:      1,
		AccessToken:  "access-token-123",
		RefreshToken: "refresh-token-456",
		MID:          "u1234567890",
		Email:        "user@example.com",
		ExportedKeys: map[string]string{"k1": "v1"},
		Transport:    line.TransportLEGY,
	}
	if err := store.Save(want); err != nil {
		t.Fatalf("Save() failed: %v", err)
	}

	if runtime.GOOS != "windows" {
		dirInfo, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("Stat(dir) failed: %v", err)
		}
		if got := dirInfo.Mode().Perm(); got != 0700 {
			t.Fatalf("dir mode = %#o, want 0700", got)
		}
		fileInfo, err := os.Stat(path)
		if err != nil {
			t.Fatalf("Stat(file) failed: %v", err)
		}
		if got := fileInfo.Mode().Perm(); got != 0600 {
			t.Fatalf("file mode = %#o, want 0600", got)
		}
	}

	got, err := store.Load()
	if err != nil {
		t.Fatalf("Load() failed: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Load() = %+v, want %+v", got, want)
	}

	if runtime.GOOS != "windows" {
		// Loosen permissions and verify Save tightens both dir and file.
		if err := os.Chmod(dir, 0755); err != nil {
			t.Fatalf("Chmod(dir) failed: %v", err)
		}
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatalf("Chmod(file) failed: %v", err)
		}
		want.LastReqSeq = 42
		if err := store.Save(want); err != nil {
			t.Fatalf("Save() after chmod failed: %v", err)
		}
		dirInfo, _ := os.Stat(dir)
		fileInfo, _ := os.Stat(path)
		if dirInfo.Mode().Perm() != 0700 || fileInfo.Mode().Perm() != 0600 {
			t.Fatalf("modes after Save = dir %#o file %#o, want 0700 / 0600", dirInfo.Mode().Perm(), fileInfo.Mode().Perm())
		}
	}

	if err := store.Delete(); err != nil {
		t.Fatalf("Delete() failed: %v", err)
	}
	if _, err := store.Load(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Load() after Delete = %v, want ErrNotFound", err)
	}
	if err := store.Delete(); err != nil {
		t.Fatalf("idempotent Delete() failed: %v", err)
	}
}

func TestFileStore_CorruptJSONErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "line-tui", "session.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not-json"), 0600); err != nil {
		t.Fatal(err)
	}
	store := FileStore{Path: path}
	_, err := store.Load()
	if err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("Load() on corrupt JSON = %v, want non-ErrNotFound error", err)
	}
	if !errors.Is(err, ErrStorageFormat) {
		t.Fatalf("Load() on corrupt JSON = %v, want ErrStorageFormat", err)
	}
}

func TestFileStore_PathResolutionAndManagerPrepare(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	tmp := t.TempDir()

	// 1. Default ~/.local/state/line-tui/session.json
	t.Setenv("LINE_TUI_STATE", "")
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp) // os.UserHomeDir on Windows
	got, err := DefaultFileStorePath()
	if err != nil {
		t.Fatalf("DefaultFileStorePath() failed: %v", err)
	}
	wantDefault := filepath.Join(tmp, ".local", "state", "line-tui", "session.json")
	if got != wantDefault {
		t.Fatalf("default path = %q, want %q", got, wantDefault)
	}

	// 2. XDG_STATE_HOME
	xdg := filepath.Join(tmp, "xdg-state")
	t.Setenv("XDG_STATE_HOME", xdg)
	got, err = DefaultFileStorePath()
	if err != nil {
		t.Fatalf("DefaultFileStorePath() with XDG_STATE_HOME failed: %v", err)
	}
	wantXDG := filepath.Join(xdg, "line-tui", "session.json")
	if got != wantXDG {
		t.Fatalf("XDG path = %q, want %q", got, wantXDG)
	}

	// 3. LINE_TUI_STATE override + Manager.PrepareStorage without D-Bus
	override := filepath.Join(tmp, "custom", "my-session.json")
	t.Setenv("LINE_TUI_STATE", override)
	got, err = DefaultFileStorePath()
	if err != nil {
		t.Fatalf("DefaultFileStorePath() with LINE_TUI_STATE failed: %v", err)
	}
	if got != override {
		t.Fatalf("override path = %q, want %q", got, override)
	}

	mgr := NewManager(FileStore{})
	if err := mgr.PrepareStorage(); err != nil {
		t.Fatalf("Manager.PrepareStorage() failed without D-Bus: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(override)); err != nil {
		t.Fatalf("PrepareStorage() did not create state dir: %v", err)
	}
}

func TestSavedSessionTransportCompatibility(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "session.json")
	store := FileStore{Path: path}

	// LEGY session loads and passes Manager.Do without error.
	if err := store.Save(&State{
		Version:     1,
		AccessToken: "legy-token",
		MID:         "u-legy",
		Transport:   line.TransportLEGY,
	}); err != nil {
		t.Fatalf("Save LEGY failed: %v", err)
	}
	mgr := NewManager(store)
	called := false
	if err := mgr.Do(func(API) error {
		called = true
		return nil
	}); err != nil {
		t.Fatalf("LEGY session Do failed: %v", err)
	}
	if !called {
		t.Fatal("LEGY session did not execute call")
	}

	// Chrome-transport sessions (empty or "chrome") must fail explicitly with ErrUnsupportedTransport.
	for _, raw := range []line.Transport{"", "chrome"} {
		if err := store.Save(&State{
			Version:     1,
			AccessToken: "chrome-token",
			MID:         "u-chrome",
			Transport:   raw,
		}); err != nil {
			t.Fatalf("Save Chrome (%q) failed: %v", raw, err)
		}
		err := mgr.Do(func(API) error {
			t.Fatalf("Chrome session (%q) unexpectedly executed call", raw)
			return nil
		})
		if !errors.Is(err, ErrUnsupportedTransport) {
			t.Fatalf("Chrome session (%q) err = %v, want ErrUnsupportedTransport", raw, err)
		}
	}
}
