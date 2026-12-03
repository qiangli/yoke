//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

// Copyright (c) 2026 qiangli
// See LICENSE for licensing information.

package agentmem

import (
	"errors"
	"os"
	"syscall"
)

func lockFile(file *os.File) (func(), error) {
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		// Closing the descriptor releases its lock.
		return func() {}, err
	}
}
