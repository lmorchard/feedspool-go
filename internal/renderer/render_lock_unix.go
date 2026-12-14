//go:build !windows

package renderer

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// renderLock is an exclusive advisory lock over one output directory.
//
// Advisory because it only stops other feedspool processes that also take it;
// it cannot stop an unrelated writer. That is enough for the case it exists
// for: an operator running `feedspool render` while cron runs `feedspool
// build` against the same output directory.
type renderLock struct {
	file *os.File
}

// renderLockPerm is the mode for the lock file. The file holds no data, so the
// permission only needs to keep other users from interfering.
const renderLockPerm = 0o600

// renderLockParentPerm is the mode for a lock file's parent directory. A
// render creates the output directory anyway; this just matches.
const renderLockParentPerm = 0o755

// acquireRenderLock takes an exclusive, non-blocking lock on path.
//
// Non-blocking on purpose: a second render should fail fast with a clear
// message rather than queue up behind a 13-minute build, and the operator
// needs to know the collision happened.
func acquireRenderLock(path string) (*renderLock, error) {
	// The lock is taken before the output directory is created, and for a
	// sub-site the directory is <output>/<slug>, so the parent may not exist
	// yet. Create it; the renderer creates the rest.
	if err := os.MkdirAll(filepath.Dir(path), renderLockParentPerm); err != nil {
		return nil, fmt.Errorf("failed to prepare render lock directory for %s: %w", path, err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, renderLockPerm)
	if err != nil {
		return nil, fmt.Errorf("failed to open render lock %s: %w", path, err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("another feedspool render is already writing this output directory (lock %s): %w", path, err)
	}
	return &renderLock{file: file}, nil
}

// release drops the lock. Safe on a nil receiver so callers can defer it
// without a nil check.
func (l *renderLock) release() {
	if l == nil || l.file == nil {
		return
	}
	_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	_ = l.file.Close()
	l.file = nil
}
