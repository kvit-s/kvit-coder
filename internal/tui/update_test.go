package tui

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/kvit-s/kvit-coder/internal/config"
	"github.com/kvit-s/kvit-coder/internal/update"
)

// The startup check can finish after :update has installed the release. Its
// result names the version this window started on, so printing it then would
// invite a second :update for a release that is already installed.
func TestUpdateDropsBackgroundNotice(t *testing.T) {
	u := &UI{}
	ch := make(chan update.Result, 1)
	ch <- update.Result{Current: "0.7.6", Latest: "v0.7.7", Available: true}
	u.updateCh = ch

	u.dropBackgroundCheck()
	out := captureStdout(t, u.pollUpdateCheck)
	if out != "" {
		t.Fatalf("background notice printed after :update: %q", out)
	}

	// Without the drop, the same result is printed once. The agent path
	// names nothing, so the installed files read as unknown.
	u = &UI{agentPath: filepath.Join(t.TempDir(), "kvit-coder")}
	ch = make(chan update.Result, 1)
	ch <- update.Result{Current: "0.7.6", Latest: "v0.7.7", Available: true}
	u.updateCh = ch
	out = captureStdout(t, u.pollUpdateCheck)
	if !strings.Contains(out, "Update available: 0.7.6 → v0.7.7") {
		t.Fatalf("notice without :update: %q", out)
	}
}

// :version reports the latest release from the file the startup check has
// written, so a result that has already arrived is not printed again after
// it. One still on its way is printed when it comes.
func TestVersionTakesFinishedCheck(t *testing.T) {
	u := &UI{agentPath: filepath.Join(t.TempDir(), "kvit-coder"), version: "0.7.6"}
	ch := make(chan update.Result, 1)
	ch <- update.Result{Current: "0.7.6", Latest: "v0.7.7", Available: true}
	u.updateCh = ch
	captureStdout(t, u.showVersion)
	if out := captureStdout(t, u.pollUpdateCheck); out != "" {
		t.Fatalf("arrived result printed again after :version: %q", out)
	}

	ch = make(chan update.Result, 1)
	u.updateCh = ch
	captureStdout(t, u.showVersion)
	ch <- update.Result{Current: "0.7.6", Latest: "v0.7.7", Available: true}
	if out := captureStdout(t, u.pollUpdateCheck); !strings.Contains(out, "Update available: 0.7.6 → v0.7.7") {
		t.Fatalf("result arriving after :version not printed: %q", out)
	}
}

// When another window has installed the release, :update only restarts this
// one, and the notice says that instead of offering an install.
func TestUpdateNoticeLine(t *testing.T) {
	got := updateNoticeLine("0.7.6", "v0.7.7", false)
	if !strings.HasPrefix(got, "Update available: 0.7.6 → v0.7.7 — :update to install") {
		t.Errorf("not installed: %q", got)
	}
	got = updateNoticeLine("0.7.6", "v0.7.7", true)
	if got != "v0.7.7 is installed, but this window still runs 0.7.6 — :update restarts it on v0.7.7" {
		t.Errorf("installed: %q", got)
	}
}

func TestVersionWord(t *testing.T) {
	cases := map[string]string{
		"kvit-coder-ui 0.7.7 (commit abc of 2026-12-12)\n":         "0.7.7",
		"kvit-coder 0.7.7 (commit abc of 2026-12-12, built now)\n": "0.7.7",
		"kvit-coder v0.7.6-3-gabcdef-dirty (commit x of y)":        "v0.7.6-3-gabcdef-dirty",
		"something else 1.0": "",
		"":                   "",
	}
	for in, want := range cases {
		if got := versionWord(in); got != want {
			t.Errorf("versionWord(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestInstalledState(t *testing.T) {
	cases := []struct {
		name, tag, running, onDisk string
		want                       installState
	}{
		{"second :update in the same window", "v0.7.7", "0.7.6", "0.7.7", installedTag},
		{"another window updated first", "v0.7.7", "0.7.6", "v0.7.7", installedTag},
		{"up to date", "v0.7.7", "0.7.7", "0.7.7", runningTag},
		{"running version, disk unreadable", "v0.7.7", "0.7.7", "", runningTag},
		{"plain update", "v0.7.7", "0.7.6", "0.7.6", needsInstall},
		{"disk unreadable", "v0.7.7", "0.7.6", "", needsInstall},
		{"back to the running version after an update", "v0.7.6", "0.7.6", "0.7.7", needsInstall},
	}
	for _, c := range cases {
		if got := installedState(c.tag, c.running, c.onDisk); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}

// The restarted UI must come back on the same session, model, effort and
// flags, whatever the original command line said.
func TestRelaunchArgs(t *testing.T) {
	u := &UI{
		configPath:     "/home/x/.kvit-coder/config.yaml",
		agentPath:      "/home/x/.local/bin/kvit-coder",
		currentSession: "2026-12-13-1vbu0x",
		models:         []config.ModelEntry{{ID: "a"}, {ID: "b"}},
		currentModel:   1,
		currentEffort:  "xhigh",
		yolo:           true,
		structured:     false,
	}
	got := strings.Join(u.relaunchArgs(), " ")
	want := "-config /home/x/.kvit-coder/config.yaml -agent-path /home/x/.local/bin/kvit-coder " +
		"-s 2026-12-13-1vbu0x -m m2 -e xhigh -yolo -structured=false"
	if got != want {
		t.Fatalf("relaunch args\n got %s\nwant %s", got, want)
	}

	u = &UI{currentSession: "s1", structured: true}
	if got := strings.Join(u.relaunchArgs(), " "); got != "-s s1" {
		t.Fatalf("no model, default flags: got %q", got)
	}
}

// Images staged for the next turn exist only in this process, so :update
// leaves the window running rather than drop them.
func TestRestartKeepsStagedImages(t *testing.T) {
	u := &UI{currentSession: "s1", structured: true, pendingImages: []string{"/tmp/a.png"}}
	var restart bool
	out := captureStdout(t, func() { restart = u.restartInto("/bin/kvit-coder-ui", "v0.7.7") })
	if restart {
		t.Fatal("restarted with a staged image")
	}
	if _, _, ok := u.Restart(); ok {
		t.Fatal("Restart set with a staged image")
	}
	if !strings.Contains(out, "1 staged image(s) would be lost") {
		t.Fatalf("message: %q", out)
	}

	u.pendingImages = nil
	out = captureStdout(t, func() { restart = u.restartInto("/bin/kvit-coder-ui", "v0.7.7") })
	path, args, ok := u.Restart()
	if !restart || !ok || path != "/bin/kvit-coder-ui" || strings.Join(args, " ") != "-s s1" {
		t.Fatalf("restart %v ok %v path %q args %q", restart, ok, path, args)
	}
	if !strings.Contains(out, "Starting v0.7.7 in this session") {
		t.Fatalf("message: %q", out)
	}
}

func TestInstalledRelease(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses shell scripts as stand-in binaries")
	}
	dir := t.TempDir()
	script := func(name, line string) string {
		p := filepath.Join(dir, name)
		body := "#!/bin/sh\necho '" + line + "'\n"
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ui := script("kvit-coder-ui", "kvit-coder-ui 0.7.7 (commit abc of 2026-12-12)")
	coder := script("kvit-coder", "kvit-coder 0.7.7 (commit abc of 2026-12-12, built now)")
	if got := installedRelease(ui, coder); got != "0.7.7" {
		t.Fatalf("matching pair: got %q", got)
	}
	old := script("kvit-coder-old", "kvit-coder 0.7.6 (commit abc of 2026-12-01, built then)")
	if got := installedRelease(ui, old); got != "" {
		t.Fatalf("mismatched pair should read as unknown, got %q", got)
	}
	if got := installedRelease(ui, filepath.Join(dir, "missing")); got != "" {
		t.Fatalf("missing binary should read as unknown, got %q", got)
	}
}
