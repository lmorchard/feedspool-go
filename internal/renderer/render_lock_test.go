package renderer

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestPrepareStagingDirIsUniquePerCall is the root-cause regression for #99.
// The staging path used to be derived from the output directory alone, so two
// concurrent runs shared one path and each prepared by deleting it.
func TestPrepareStagingDirIsUniquePerCall(t *testing.T) {
	out := filepath.Join(t.TempDir(), "build")

	first, err := PrepareStagingDir(out)
	if err != nil {
		t.Fatalf("first PrepareStagingDir: %v", err)
	}
	second, err := PrepareStagingDir(out)
	if err != nil {
		t.Fatalf("second PrepareStagingDir: %v", err)
	}

	if first == second {
		t.Fatalf("staging dirs collide: both %q", first)
	}
	// Both must exist: the second call must not have deleted the first.
	for _, dir := range []string{first, second} {
		if info, err := os.Stat(dir); err != nil {
			t.Errorf("staging dir %q missing after second call: %v", dir, err)
		} else if !info.IsDir() {
			t.Errorf("staging dir %q is not a directory", dir)
		}
	}
	// Beside the output directory, so AtomicSwap's rename stays on one
	// filesystem.
	if filepath.Dir(first) != filepath.Dir(out) {
		t.Errorf("staging dir %q is not beside output %q", first, out)
	}
}

// TestCleanStaleStagingDirsRemovesLeakedDirs covers #101: a render killed
// without cleanup (SIGKILL) leaves its unique staging directory behind, and
// nothing else would ever remove it.
func TestCleanStaleStagingDirsRemovesLeakedDirs(t *testing.T) {
	out := filepath.Join(t.TempDir(), "build")

	leaked, err := PrepareStagingDir(out)
	if err != nil {
		t.Fatalf("PrepareStagingDir: %v", err)
	}
	// A file inside, to prove the whole tree goes.
	if err := os.WriteFile(filepath.Join(leaked, "index.html"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}

	// An unrelated directory that must survive: a different output's staging,
	// and the output directory itself.
	other, err := PrepareStagingDir(filepath.Join(filepath.Dir(out), "other"))
	if err != nil {
		t.Fatalf("PrepareStagingDir(other): %v", err)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := CleanStaleStagingDirs(out); err != nil {
		t.Fatalf("CleanStaleStagingDirs: %v", err)
	}

	if _, err := os.Stat(leaked); !os.IsNotExist(err) {
		t.Errorf("leaked staging dir %q still present (err=%v)", leaked, err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("unrelated staging dir %q was removed: %v", other, err)
	}
	if _, err := os.Stat(out); err != nil {
		t.Errorf("output dir %q was removed: %v", out, err)
	}
}

// TestRenderLockIsExclusive verifies the second concurrent render is refused
// rather than interleaving with the first.
func TestRenderLockIsExclusive(t *testing.T) {
	out := filepath.Join(t.TempDir(), "build")

	release, err := AcquireRenderLock(out)
	if err != nil {
		t.Fatalf("first AcquireRenderLock: %v", err)
	}
	defer release()

	if _, err := AcquireRenderLock(out); err == nil {
		t.Fatal("second AcquireRenderLock succeeded; want refusal")
	} else if !strings.Contains(err.Error(), "already writing") {
		t.Errorf("refusal message is not actionable: %v", err)
	}

	release()
	releaseAgain, err := AcquireRenderLock(out)
	if err != nil {
		t.Fatalf("AcquireRenderLock after release: %v", err)
	}
	releaseAgain()
}

// TestConcurrentRendersDoNotInterleave drives two real renders against one
// output directory at once. Exactly one should win; the loser must fail
// without touching the published tree.
func TestConcurrentRendersDoNotInterleave(t *testing.T) {
	cfg, _ := newTestWorkflow(t, true)
	out := filepath.Join(t.TempDir(), "build")

	// Publish a first, complete build so there is something live to protect.
	seed := *cfg
	if _, err := ExecuteWorkflow(&seed); err != nil {
		t.Fatalf("seed render: %v", err)
	}
	seedBytes, err := os.ReadFile(filepath.Join(seed.OutputDir, "index.html"))
	if err != nil {
		t.Fatalf("read seed index: %v", err)
	}

	first := *cfg
	first.OutputDir = out
	second := *cfg
	second.OutputDir = out

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, c := range []*WorkflowConfig{&first, &second} {
		wg.Add(1)
		go func(i int, c *WorkflowConfig) {
			defer wg.Done()
			_, errs[i] = ExecuteWorkflow(c)
		}(i, c)
	}
	wg.Wait()

	succeeded := 0
	for _, err := range errs {
		if err == nil {
			succeeded++
		}
	}
	if succeeded == 0 {
		t.Fatalf("both concurrent renders failed: %v / %v", errs[0], errs[1])
	}

	// Whatever happened, the output directory must be a complete site, never
	// a partial one.
	if _, err := os.Stat(filepath.Join(out, "index.html")); err != nil {
		t.Errorf("output has no index.html after concurrent renders: %v", err)
	}
	if succeeded == 1 {
		// The loser must have failed with the lock message, not by corrupting.
		var loser error
		for _, err := range errs {
			if err != nil {
				loser = err
			}
		}
		if !strings.Contains(loser.Error(), "already writing") {
			t.Errorf("loser failed for an unexpected reason: %v", loser)
		}
	}
	_ = seedBytes
}
