package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/kvit-s/kvit-coder/internal/update"
)

// updateUsage is the text for `kvit-coder update --help` and a mistyped
// update command.
func updateUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: kvit-coder update [<tag>]")
	fmt.Fprintln(w, "       kvit-coder update --check [--json]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "update          installs the newest release over this kvit-coder and the kvit-coder-ui")
	fmt.Fprintln(w, "                beside it, with their short names kc and kcu, when it is newer than this build.")
	fmt.Fprintln(w, "                The archive is checked against the release's checksums.txt first. It asks")
	fmt.Fprintln(w, "                nothing; programs already running keep running, and the next start is the new build.")
	fmt.Fprintln(w, "update <tag>    installs that release instead, newer or older (v0.7.7 or 0.7.7).")
	fmt.Fprintln(w, "update --check  says whether a newer release exists and installs nothing;")
	fmt.Fprintln(w, "                --json prints {\"current\", \"latest\", \"available\"}.")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "The last line of standard output says what was done. Exit status 0 means the release")
	fmt.Fprintln(w, "is installed, now or already; 1 means it is not, and the last line of standard error")
	fmt.Fprintln(w, "says why; 2 is a mistyped command.")
}

// runUpdate implements "kvit-coder update". Like acp and auth it is
// intercepted before flag.Parse. Its arguments are read in any order, so
// `update v0.7.7` and `update --check --json` both work.
func runUpdate(args []string, stdout, stderr io.Writer) int {
	opts := update.CommandOptions{Current: version}
	for _, a := range args {
		switch a {
		case "--check", "-check":
			opts.CheckOnly = true
		case "--json", "-json":
			opts.JSON = true
		case "help", "--help", "-help", "-h":
			updateUsage(stdout)
			return 0
		default:
			if strings.HasPrefix(a, "-") {
				fmt.Fprintf(stderr, "kvit-coder update: unknown flag %s\n\n", a)
				updateUsage(stderr)
				return 2
			}
			if opts.Tag != "" {
				fmt.Fprintf(stderr, "kvit-coder update: one release at a time, not %s and %s\n\n", opts.Tag, a)
				updateUsage(stderr)
				return 2
			}
			opts.Tag = a
		}
	}
	switch {
	case opts.JSON && !opts.CheckOnly:
		fmt.Fprintln(stderr, "kvit-coder update: --json goes with --check")
		return 2
	case opts.CheckOnly && opts.Tag != "":
		fmt.Fprintln(stderr, "kvit-coder update: --check reads the newest release; it takes no tag")
		return 2
	}
	return update.RunCommand(opts, stdout, stderr)
}
