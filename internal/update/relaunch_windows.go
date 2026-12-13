//go:build windows

package update

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
)

// Relaunch starts the program at path on this console, waits for it, and
// exits with its status. Windows cannot replace a running process the way
// exec does on unix, so the old build stays in memory, idle, until the new
// one ends. It returns only when the program cannot be started.
//
// Ctrl-C reaches every process on the console. The old build catches it and
// drops it, as the UI does while a turn runs, so the new one decides what it
// means; left to the default, it would end the old process and hand the
// console back to the shell while the new one still reads from it.
func Relaunch(path string, args []string) error {
	interrupts := make(chan os.Signal, 4)
	signal.Notify(interrupts, os.Interrupt)
	go func() {
		for range interrupts {
		}
	}()
	cmd := exec.Command(path, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		signal.Stop(interrupts)
		return err
	}
	err := cmd.Wait()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		os.Exit(0)
	case errors.As(err, &exitErr):
		os.Exit(exitErr.ExitCode())
	}
	os.Exit(1)
	return nil
}
