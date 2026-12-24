//go:build !darwin && !linux

package session

import "os"

func isOwnedByCurrentUser(os.FileInfo) bool { return true }
