package renderer

import (
	"fmt"
	"os"
	"path/filepath"
)

// AtomicSwap moves originalDir to oldDir, then renderDir to originalDir, and removes oldDir.
func AtomicSwap(renderDir, originalDir string) error {
	oldDir := originalDir + ".old"
	_ = os.RemoveAll(oldDir)

	if err := os.Rename(originalDir, oldDir); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to move old directory aside: %w", err)
	}
	if err := os.Rename(renderDir, originalDir); err != nil {
		_ = os.Rename(oldDir, originalDir) // Try to put original back
		return fmt.Errorf("failed to put new directory in place: %w", err)
	}
	_ = os.RemoveAll(oldDir)
	return nil
}

// PrepareStagingDir creates a staging directory unique to this run.
//
// The path must be unique per run. Deriving it from the output directory alone
// (`outputDir + ".new"`) made every run aimed at one output share a path, so a
// second run's preparation deleted the first run's in-flight tree; the first
// then failed writing a file and, worse, still swapped its partial output into
// place (#99). MkdirTemp also creates the directory, which is what callers
// need: a site renderer creates nested directories under it and does not
// create the root.
//
// The directory is placed beside the output directory so the final rename in
// AtomicSwap stays on one filesystem.
func PrepareStagingDir(originalDir string) (string, error) {
	parent := filepath.Dir(originalDir)
	base := filepath.Base(originalDir)
	renderDir, err := os.MkdirTemp(parent, base+".new-*")
	if err != nil {
		return "", fmt.Errorf("failed to create staging directory: %w", err)
	}
	return renderDir, nil
}

// SetupStagingDir prepares a temporary staging directory if clean is requested.
// It returns the temporary directory name and a cleanup function to defer.
func SetupStagingDir(clean bool, outputDir string) (renderDir string, cleanup func(), err error) {
	if !clean {
		return outputDir, func() {}, nil
	}

	renderDir, err = PrepareStagingDir(outputDir)
	if err != nil {
		return "", nil, err
	}

	cleanup = func() {
		os.RemoveAll(renderDir)
	}

	return renderDir, cleanup, nil
}

// AcquireRenderLock takes the exclusive per-output render lock.
//
// Callers hold it for the whole render and must release it. A second render
// against the same output directory fails immediately rather than interleaving
// with the first.
func AcquireRenderLock(outputDir string) (release func(), err error) {
	lock, err := acquireRenderLock(outputDir + ".lock")
	if err != nil {
		return nil, err
	}
	return lock.release, nil
}
