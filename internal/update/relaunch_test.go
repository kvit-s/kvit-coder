package update

import (
	"errors"
	"os"
	"os/exec"
	"testing"
)

// TestHelperRelaunch is not a test of its own. Started with
// KVIT_RELAUNCH_STAGE=1 it relaunches this test binary as stage 2, which
// exits with status 7: the status the caller sees has to be stage 2's, on
// unix because exec replaced the process and on Windows because Relaunch
// waited for the child and passed its status on.
func TestHelperRelaunch(t *testing.T) {
	switch os.Getenv("KVIT_RELAUNCH_STAGE") {
	case "1":
		self, err := os.Executable()
		if err != nil {
			os.Exit(3)
		}
		os.Setenv("KVIT_RELAUNCH_STAGE", "2")
		if err := Relaunch(self, []string{"-test.run=^TestHelperRelaunch$"}); err != nil {
			os.Exit(4)
		}
		os.Exit(5) // Relaunch returned without an error
	case "2":
		os.Exit(7)
	}
}

func TestRelaunch(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestHelperRelaunch$")
	cmd.Env = append(os.Environ(), "KVIT_RELAUNCH_STAGE=1")
	err = cmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 7 {
		t.Fatalf("relaunched program's status not passed on: %v", err)
	}

	if err := Relaunch(self+"-missing", nil); err == nil {
		t.Fatal("Relaunch of a missing program returned no error")
	}
}
