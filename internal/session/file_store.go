package session

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

const defaultFileStoreName = "session.json"

// FileStore persists session state in a private 0600 JSON file inside a 0700
// directory. It implements Store and StoragePreparer without contacting D-Bus,
// Secret Service, or systemd.
type FileStore struct {
	Path string
}

// DefaultFileStorePath returns the session file path used by FileStore when
// Path is empty: $LINE_TUI_STATE, else $XDG_STATE_HOME/line-tui/session.json,
// else ~/.local/state/line-tui/session.json.
func DefaultFileStorePath() (string, error) {
	if override := os.Getenv("LINE_TUI_STATE"); override != "" {
		return filepath.Abs(override)
	}
	stateHome := os.Getenv("XDG_STATE_HOME")
	if stateHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		stateHome = filepath.Join(home, ".local", "state")
	}
	return filepath.Abs(filepath.Join(stateHome, "line-tui", defaultFileStoreName))
}

func (s FileStore) resolvePath() (string, error) {
	if s.Path != "" {
		return filepath.Abs(s.Path)
	}
	return DefaultFileStorePath()
}

func openPrivateSessionDir(dir string) (*sessionFiles, error) {
	if err := durableMkdirAll(dir); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || !isOwnedByCurrentUser(info) {
		return nil, ErrUnsafeStorage
	}
	if info.Mode().Perm() != 0700 {
		if err := os.Chmod(dir, 0700); err != nil {
			return nil, err
		}
	}
	return openSessionFiles(dir, false)
}

func (s FileStore) Prepare() error {
	path, err := s.resolvePath()
	if err != nil {
		return err
	}
	files, err := openPrivateSessionDir(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer files.root.Close()

	probe := ".prepare-" + rand.Text()
	f, err := openPrivateFile(files.root, probe, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_ = f.Close()
	if err := files.root.Remove(probe); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s FileStore) Load() (*State, error) {
	path, err := s.resolvePath()
	if err != nil {
		return nil, err
	}
	files, err := openSessionFiles(filepath.Dir(path), false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	defer files.root.Close()

	data, err := files.read(filepath.Base(path))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	defer clear(data)
	return decodeSession(data)
}

func (s FileStore) Save(state *State) error {
	if state == nil {
		return errors.New("could not encode credential session")
	}
	plain, err := json.Marshal(state)
	if err != nil || len(plain) > maxSessionBytes-1024 {
		return errors.New("could not encode credential session")
	}
	defer clear(plain)

	path, err := s.resolvePath()
	if err != nil {
		return err
	}
	files, err := openPrivateSessionDir(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer files.root.Close()

	name := filepath.Base(path)
	if info, err := files.root.Lstat(name); err == nil {
		if !info.Mode().IsRegular() || !isOwnedByCurrentUser(info) {
			return ErrUnsafeStorage
		}
		if info.Mode().Perm() != 0600 {
			if err := os.Chmod(path, 0600); err != nil {
				return err
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	if err := files.replace(name, plain); err != nil {
		return err
	}
	if info, err := files.root.Lstat(name); err == nil && info.Mode().Perm() != 0600 {
		if err := os.Chmod(path, 0600); err != nil {
			return err
		}
	}
	return nil
}

func (s FileStore) Delete() error {
	path, err := s.resolvePath()
	if err != nil {
		return err
	}
	files, err := openSessionFiles(filepath.Dir(path), false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer files.root.Close()
	return files.remove(filepath.Base(path))
}
