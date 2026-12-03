//go:build !darwin && !dragonfly && !freebsd && !illumos && !linux && !netbsd && !openbsd && !windows

// Copyright (c) 2026 qiangli
// See LICENSE for licensing information.

package agentmem

import (
	"os"
	"sync"
)

var notesMu sync.Mutex

func lockFile(*os.File) (func(), error) {
	notesMu.Lock()
	return notesMu.Unlock, nil
}
