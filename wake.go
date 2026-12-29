package main

// A newly approved job has to be sampled soon, not at the next slow tick.
// Whoever approves it writes a byte to a FIFO of the service, which sleeps on it
// at no cost.

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

func wakePath() string { return filepath.Join(stateDir(), "wake") }

// wakeService tells the service; without one there is nothing to do.
func wakeService() {
	if f, err := os.OpenFile(wakePath(), os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
		_, _ = f.Write([]byte{1})
		_ = f.Close()
	}
}

// listen calls heard each time somebody wakes the service.
func listen(heard func()) error {
	if err := privateDir(stateDir()); err != nil {
		return err
	}
	if err := syscall.Mkfifo(wakePath(), 0o600); err != nil && !errors.Is(err, syscall.EEXIST) {
		return err
	}
	// Open for writing too, so that reading never meets an end of file.
	f, err := os.OpenFile(wakePath(), os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	go func() {
		for buffer := make([]byte, 64); ; heard() {
			if _, err := f.Read(buffer); err != nil {
				return
			}
		}
	}()
	return nil
}
