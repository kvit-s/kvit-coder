//go:build windows

package procutil

import (
	"os/exec"
	"strings"
	"testing"
)

// The shell kvit-coder resolves finds ls, cat and head when started as the
// Shell tool starts it. Started directly, Git for Windows' sh.exe has only the
// Windows PATH, where a default install puts none of them.
func TestShellFindsItsOwnPrograms(t *testing.T) {
	sh, err := ResolveShell()
	if err != nil {
		t.Skipf("no POSIX shell on this machine: %v", err)
	}
	cmd := exec.Command(sh, "-c", "ls / >/dev/null && cat </dev/null && head -c 0 </dev/null && echo found")
	cmd.Env = ShellEnv(sh, nil)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "found") {
		t.Errorf("%s: %v\n%s", sh, err, out)
	}
}
