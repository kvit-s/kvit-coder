//go:build windows

package update

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestHelperHold is not a test of its own. Started as a child with
// KVIT_UPDATE_TEST_HOLD=1, it sleeps, so the file it was started from is a
// running program for as long as the test needs.
func TestHelperHold(t *testing.T) {
	if os.Getenv("KVIT_UPDATE_TEST_HOLD") != "1" {
		return
	}
	time.Sleep(2 * time.Minute)
	os.Exit(0)
}

// startHeld runs exe as TestHelperHold, with no console window.
func startHeld(t *testing.T, exe string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(exe, "-test.run=^TestHelperHold$")
	cmd.Env = append(os.Environ(), "KVIT_UPDATE_TEST_HOLD=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	return cmd
}

// After :update, the UI restarts from the new file while the old process
// waits for it (Relaunch). A second :update in that window then finds the
// first update's .old still running, so it can be neither removed nor
// replaced, and the running file has to be moved aside under another name.
func TestInstallWindowsTwiceWhileRunning(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	dest := filepath.Join(binDir, "kvit-coder-ui.exe")
	if err := copyFile(self, dest, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "kvit-coder-ui.exe")
	if err := copyFile(self, src, 0o755); err != nil {
		t.Fatal(err)
	}

	first := startHeld(t, dest) // the window started before any update
	if err := installWindows([][2]string{{src, dest}}); err != nil {
		t.Fatalf("first update: %v", err)
	}
	second := startHeld(t, dest) // the window :update restarted into
	if err := installWindows([][2]string{{src, dest}}); err != nil {
		t.Fatalf("second update while the first window still runs: %v", err)
	}
	if staged := PendingStaged(binDir); len(staged) != 0 {
		t.Errorf("staged files left: %v", staged)
	}

	// Both old programs still run from files moved aside; the next start
	// after they end removes those files.
	for _, c := range []*exec.Cmd{first, second} {
		_ = c.Process.Kill()
		_, _ = c.Process.Wait()
	}
	CleanupBackups(binDir)
	entries, err := os.ReadDir(binDir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if got := strings.Join(names, " "); got != "kvit-coder-ui.exe" {
		t.Errorf("after cleanup the dir holds %s", got)
	}
}
