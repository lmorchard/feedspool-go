//go:build windows

package renderer

// renderLock is a no-op on Windows, where flock is unavailable.
//
// This means two concurrent renders against one output directory can still
// collide on Windows. The unique staging directory (PrepareStagingDir) still
// keeps them from deleting each other's in-flight trees, and the
// do-not-swap-on-failure rule still keeps a failed run from publishing a
// partial site; only the short window around AtomicSwap's rename remains.
type renderLock struct{}

func acquireRenderLock(path string) (*renderLock, error) {
	return &renderLock{}, nil
}

func (l *renderLock) release() {}
