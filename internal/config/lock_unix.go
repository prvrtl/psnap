//go:build unix

package config

import (
	"errors"
	"os"
	"syscall"
)

var ErrLocked = errors.New("another sync is already running")

// Lock keeps the background agent and a manual `psnap sync` from running at
// the same time.
func Lock() (func(), error) {
	if err := os.MkdirAll(Home(), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path("sync.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, ErrLocked
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}
