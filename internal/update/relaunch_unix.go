//go:build !windows

package update

import (
	"os"
	"syscall"
)

// Relaunch replaces this process with the program at path, which keeps its
// process id, its terminal and its environment. It returns only when that
// fails; the caller is then still the old build and can say so.
func Relaunch(path string, args []string) error {
	return syscall.Exec(path, append([]string{path}, args...), os.Environ())
}
