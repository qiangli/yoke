// Copyright (c) 2026 qiangli
// See LICENSE for licensing information.

package agentmem

import (
	"os"
	"syscall"
	"unsafe"
)

var (
	kernel32     = syscall.NewLazyDLL("kernel32.dll")
	lockFileEx   = kernel32.NewProc("LockFileEx")
	unlockFileEx = kernel32.NewProc("UnlockFileEx")
)

func lockFile(file *os.File) (func(), error) {
	const exclusive = 2 // LOCKFILE_EXCLUSIVE_LOCK
	var offset syscall.Overlapped
	handle := file.Fd()
	// The sentinel is empty. Lock the first byte, which is beyond EOF.
	result, _, err := lockFileEx.Call(handle, exclusive, 0, 1, 0, uintptr(unsafe.Pointer(&offset)))
	if result == 0 {
		return nil, err
	}
	return func() {
		unlockFileEx.Call(handle, 0, 1, 0, uintptr(unsafe.Pointer(&offset)))
	}, nil
}
