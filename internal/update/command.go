package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// DefaultCommandTimeout bounds one `kvit-coder update`. Kvit Works stops
// waiting for the command after five minutes, so it ends a little sooner with
// a line of its own saying why. A release archive is about 17 MB, so this
// allows a connection of roughly 65 KB/s.
const DefaultCommandTimeout = 4*time.Minute + 30*time.Second

// CommandOptions is one run of `kvit-coder update`.
type CommandOptions struct {
	// Current is the running build's version as --version prints it: "0.7.6"
	// from a release, "v0.7.6-3-gabc1234-dirty" or "dev" from a checkout.
	Current string
	// Tag is the release to install, newer or older; empty means the newest.
	Tag string
	// CheckOnly reports the newest release and installs nothing.
	CheckOnly bool
	// JSON prints the CheckOnly result as one JSON object.
	JSON bool
	// Executable is the agent program to replace; empty means this process's
	// own file. kvit-coder-ui beside it is replaced with it.
	Executable string
	// Timeout bounds the whole run; zero means DefaultCommandTimeout.
	Timeout time.Duration
}

// CheckReport is what `kvit-coder update --check --json` prints.
type CheckReport struct {
	Current   string `json:"current"`
	Latest    string `json:"latest"`
	Available bool   `json:"available"`
}

// RunCommand carries out `kvit-coder update` and returns its exit status. It
// asks nothing and reads nothing from standard input, so it runs the same
// from a terminal and from a program with standard input closed.
//
// Progress goes to stdout, whose last line says what was done. Exit status 0
// means the release asked for (the newest, unless a tag was given) is
// installed, now or already; with CheckOnly it means the newest release could
// be read. Any other outcome exits 1, and the last line of stderr is one
// sentence saying why.
func RunCommand(opts CommandOptions, stdout, stderr io.Writer) int {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultCommandTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	c := &command{opts: opts, timeout: timeout, stdout: stdout, stderr: stderr}
	if opts.CheckOnly {
		return c.check(ctx)
	}
	return c.install(ctx)
}

type command struct {
	opts           CommandOptions
	timeout        time.Duration
	stdout, stderr io.Writer
}

func (c *command) say(format string, args ...any) {
	fmt.Fprintf(c.stdout, format+"\n", args...)
}

// fail writes the reason as the last line of stderr and returns 1.
func (c *command) fail(format string, args ...any) int {
	fmt.Fprintln(c.stderr, sentence(fmt.Sprintf(format, args...)))
	return 1
}

func (c *command) check(ctx context.Context) int {
	res, err := Check(ctx, c.opts.Current)
	if err != nil {
		return c.failCheck(err)
	}
	NoteCheck(res.Latest)
	if c.opts.JSON {
		enc := json.NewEncoder(c.stdout)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(CheckReport{Current: c.opts.Current, Latest: res.Latest, Available: res.Available}); err != nil {
			return c.fail("The result could not be written: %v", err)
		}
		return 0
	}
	current := displayVersion(c.opts.Current)
	switch {
	case !knowsVersion(c.opts.Current):
		c.say("This is a development build with no version of its own; the newest release is %s.", res.Latest)
	case res.Available:
		c.say("%s is newer than this build (%s); kvit-coder update installs it.", res.Latest, current)
	case Compare(c.opts.Current, res.Latest) > 0:
		c.say("This build (%s) is ahead of the newest release, %s.", current, res.Latest)
	default:
		c.say("Already up to date: %s is the newest release.", res.Latest)
	}
	return 0
}

func (c *command) install(ctx context.Context) int {
	coderDest, uiDest, err := commandDestinations(c.opts.Executable)
	if err != nil {
		return c.fail("Cannot tell which files to update: %s", plainError(err))
	}
	dirs := uniqueDirs(coderDest, uiDest)
	current := c.opts.Current
	tag := NormalizeTag(c.opts.Tag)

	if tag == "" {
		res, err := Check(ctx, current)
		if !knowsVersion(current) {
			if err == nil {
				NoteCheck(res.Latest)
				return c.fail("This is a development build with no version of its own, so it cannot tell whether a release is newer; kvit-coder update %s installs the newest one", res.Latest)
			}
			return c.fail("This is a development build with no version of its own, so it cannot tell whether a release is newer; name the release to install, as kvit-coder update <tag>")
		}
		if err != nil {
			return c.failCheck(err)
		}
		NoteCheck(res.Latest)
		switch cmp := Compare(current, res.Latest); {
		case cmp > 0:
			c.say("This build (%s) is ahead of the newest release, %s; nothing was installed.", displayVersion(current), res.Latest)
			return 0
		case cmp == 0 && !c.reportStaged(dirs):
			c.say("Already up to date: %s is the newest release.", res.Latest)
			return 0
		}
		tag = res.Latest
	} else if knowsVersion(current) && Compare(current, tag) == 0 && !c.reportStaged(dirs) {
		c.say("%s is already installed.", tag)
		return 0
	}

	// Find out before downloading whether the files can be replaced at all,
	// so a folder that cannot be written fails at once and leaves nothing
	// half done.
	for _, d := range dirs {
		if err := checkWritable(d); err != nil {
			var pe *fs.PathError
			if errors.As(err, &pe) {
				err = pe.Err
			}
			return c.fail("kvit-coder cannot write to %s (%s), so nothing was installed", d, plainError(err))
		}
	}

	c.say("Installing %s for %s/%s over:", tag, runtime.GOOS, runtime.GOARCH)
	c.say("  %s", coderDest)
	if uiDest != "" {
		c.say("  %s", uiDest)
	} else {
		c.say("There is no kvit-coder-ui beside it, so only kvit-coder is updated.")
	}
	if err := InstallRelease(ctx, tag, coderDest, uiDest); err != nil {
		return c.failInstall(ctx, tag, err)
	}
	if runtime.GOOS == "windows" {
		c.say("The previous files are kept as .old and removed the next time kvit-coder starts.")
	}
	c.say("%s", doneLine(current, tag))
	return 0
}

// reportStaged says whether a previous update on Windows left new files
// staged as .new because it could not move them into place, and if so says
// that they are installed again. Without this, a run after such an update
// would find the agent already on the release and leave the rest behind.
func (c *command) reportStaged(dirs []string) bool {
	staged := PendingStaged(dirs...)
	if len(staged) == 0 {
		return false
	}
	c.say("A previous update left %s staged; installing the release again to finish it.", strings.Join(staged, ", "))
	return true
}

func (c *command) failCheck(err error) int {
	if errors.Is(err, context.DeadlineExceeded) {
		return c.fail("GitHub did not say which release is newest within %s", humanDuration(c.timeout))
	}
	return c.fail("Could not read the newest release from GitHub: %s", plainError(err))
}

func (c *command) failInstall(ctx context.Context, tag string, err error) int {
	var pending *Pending
	var verify *VerifyError
	var status *StatusError
	switch {
	case errors.As(err, &pending):
		fmt.Fprintln(c.stderr, "To finish by hand once no kvit-coder program is running:")
		for _, pr := range pending.Pairs {
			fmt.Fprintf(c.stderr, "  move /Y %q %q\n", pr[0], pr[1])
		}
		return c.fail("%s is downloaded and verified, but Windows would not let it replace %d running file(s); the new files wait beside them as .new, and kvit-coder update tries again", tag, len(pending.Pairs))
	case errors.As(err, &verify):
		return c.fail("The download of %s did not match its checksum, so nothing was installed", tag)
	case errors.As(err, &status) && status.Code == http.StatusNotFound:
		return c.fail("GitHub has no %s release for %s/%s, so nothing was installed", tag, runtime.GOOS, runtime.GOARCH)
	case errors.As(err, &status):
		return c.fail("Could not download %s: GitHub answered %s", tag, status.Status)
	case errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil:
		// Only the download watches the deadline, so nothing was replaced.
		return c.fail("The download of %s did not finish within %s, so nothing was installed", tag, humanDuration(c.timeout))
	}
	return c.fail("Could not install %s: %s", tag, plainError(err))
}

// commandDestinations finds the agent to replace, following the short name
// and symlinks it was started through, and kvit-coder-ui beside it.
func commandDestinations(exe string) (coder, ui string, err error) {
	if exe == "" {
		exe, err = os.Executable()
		if err != nil {
			return "", "", fmt.Errorf("cannot locate the running program: %w", err)
		}
	}
	coder = Resolve(exe)
	st, err := os.Stat(coder)
	if err != nil {
		return "", "", err
	}
	if !st.Mode().IsRegular() {
		return "", "", fmt.Errorf("%s is not a file", coder)
	}
	return coder, SiblingUI(coder), nil
}

func uniqueDirs(paths ...string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range paths {
		if p == "" {
			continue
		}
		d := filepath.Dir(p)
		key := d
		if runtime.GOOS == "windows" {
			key = strings.ToLower(d)
		}
		if !seen[key] {
			seen[key] = true
			out = append(out, d)
		}
	}
	return out
}

// checkWritable makes and removes a file in dir, which an install needs to do.
func checkWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".kvit-update-check-*")
	if err != nil {
		return err
	}
	name := f.Name()
	f.Close()
	return os.Remove(name)
}

// versionNumber matches a version that names a release or a commit past one:
// "0.7.6", "v0.7.6-3-gabc1234-dirty". "dev", "unknown" and the bare commit id
// `git describe --always` prints in a clone without tags do not match.
var versionNumber = regexp.MustCompile(`^[vV]?[0-9]+\.[0-9]+`)

func knowsVersion(v string) bool {
	return versionNumber.MatchString(strings.TrimSpace(v))
}

// displayVersion writes a build's version the way release tags are written.
func displayVersion(v string) string {
	v = strings.TrimSpace(v)
	if knowsVersion(v) && !strings.HasPrefix(v, "v") && !strings.HasPrefix(v, "V") {
		return "v" + v
	}
	return v
}

// doneLine is the last line after an install.
func doneLine(current, tag string) string {
	switch {
	case !knowsVersion(current):
		return fmt.Sprintf("Installed %s in place of a development build.", tag)
	case Compare(current, tag) > 0:
		return fmt.Sprintf("Installed %s in place of the newer %s.", tag, displayVersion(current))
	case Compare(current, tag) == 0:
		return fmt.Sprintf("Installed %s again.", tag)
	}
	return fmt.Sprintf("Updated from %s to %s.", displayVersion(current), tag)
}

// plainError is the part of an error a person can act on: for a request,
// what the network said without the URL around it, which the sentence it goes
// into names already.
func plainError(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	msg := strings.TrimPrefix(err.Error(), "update check: ")
	return strings.TrimRight(msg, ". ")
}

// sentence makes one line of a message and ends it with a full stop.
func sentence(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if s != "" && !strings.HasSuffix(s, ".") && !strings.HasSuffix(s, "?") && !strings.HasSuffix(s, "!") {
		s += "."
	}
	return s
}

func humanDuration(d time.Duration) string {
	if d < time.Second {
		return d.String()
	}
	d = d.Round(time.Second)
	unit := func(n int, name string) string {
		if n == 1 {
			return "1 " + name
		}
		return fmt.Sprintf("%d %ss", n, name)
	}
	m, s := int(d/time.Minute), int(d%time.Minute/time.Second)
	switch {
	case m > 0 && s > 0:
		return unit(m, "minute") + " " + unit(s, "second")
	case m > 0:
		return unit(m, "minute")
	}
	return unit(s, "second")
}
