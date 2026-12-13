package tui

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/kvit-s/kvit-coder/internal/update"
)

// updateAutoEnabled reports whether the background release check may run:
// the config gate and the environment opt-out both apply.
func (u *UI) updateAutoEnabled() bool {
	if update.DisabledByEnv() {
		return false
	}
	if u.cfg == nil {
		return true
	}
	return u.cfg.Updates.AutoCheckEnabled()
}

// updateInterval is the minimum time between automatic checks.
func (u *UI) updateInterval() time.Duration {
	if u.cfg == nil {
		return update.DefaultInterval
	}
	return u.cfg.Updates.Interval()
}

// updateConfigLine is the :config row describing the check.
func (u *UI) updateConfigLine() string {
	if !u.updateAutoEnabled() {
		return "Updates: auto-check off"
	}
	interval := u.updateInterval()
	if interval >= 24*time.Hour && interval%(24*time.Hour) == 0 {
		days := interval / (24 * time.Hour)
		if days == 1 {
			return "Updates: auto-check daily"
		}
		return fmt.Sprintf("Updates: auto-check every %d days", days)
	}
	return fmt.Sprintf("Updates: auto-check every %s", interval.Round(time.Hour))
}

// cachedUpdateNotice replays the last known release when it is newer than
// this build, so a fresh start says so without waiting on the network.
func (u *UI) cachedUpdateNotice() string {
	if !u.updateAutoEnabled() || update.IsDevVersion(u.version) {
		return ""
	}
	st := update.LoadState()
	if st == nil || st.LatestTag == "" {
		return ""
	}
	if !update.NewerThan(u.bannerVersion(), st.LatestTag) {
		return ""
	}
	return u.updateNotice(u.bannerVersion(), st.LatestTag)
}

// updateNotice is the line that says a newer release exists. It looks at the
// installed files first: another window's :update may have put the release
// there while this one kept running the old build, and then :update only
// restarts this window.
func (u *UI) updateNotice(current, latest string) string {
	return updateNoticeLine(current, latest, u.installedIs(latest))
}

func updateNoticeLine(current, latest string, installed bool) string {
	if installed {
		return fmt.Sprintf("%s is installed, but this window still runs %s — :update restarts it on %s",
			latest, current, latest)
	}
	return fmt.Sprintf("Update available: %s → %s — :update to install (%s)",
		current, latest, update.ReleaseURL(latest))
}

// maybeStartUpdateCheck fires the once-per-interval background query. It
// never blocks startup and never prints: the result surfaces at the top of
// the loop through pollUpdateCheck.
func (u *UI) maybeStartUpdateCheck() {
	if !u.updateAutoEnabled() || update.IsDevVersion(u.version) {
		return
	}
	if !update.ShouldAutoCheck(time.Now(), u.version, update.LoadState(), true, u.updateInterval()) {
		return
	}
	ch := make(chan update.Result, 1)
	u.updateCh = ch
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		res, err := update.Check(ctx, u.version)
		if err != nil {
			// Still note the attempt, so an offline machine tries once per
			// interval rather than on every start.
			update.NoteCheck("")
			return
		}
		update.NoteCheck(res.Latest)
		ch <- res
	}()
}

// pollUpdateCheck prints the background result, once, when it names a newer
// release. It runs at the top of the loop, never inside the composer.
func (u *UI) pollUpdateCheck() {
	if u.updateCh == nil || u.updateNoted {
		return
	}
	select {
	case res := <-u.updateCh:
		u.updateCh = nil
		if res.Available {
			fmt.Println(u.updateNotice(res.Current, res.Latest))
			fmt.Println()
			u.updateNoted = true
		}
	default:
	}
}

// takeFinishedCheck takes the startup check's result when it has already
// arrived, without printing it. The check writes what it found to the state
// file before handing the result over, so :version, which reads that file,
// has just said the same thing. A check still running is left alone: its
// line, printed later, is news.
func (u *UI) takeFinishedCheck() {
	if u.updateCh == nil {
		return
	}
	select {
	case <-u.updateCh:
		u.updateCh = nil
	default:
	}
}

// finishStagedUpdates reports binaries a previous Windows :update staged but
// could not move, and cleans nothing else. The .old backups from a
// successful swap are removed by the next start in main.
func (u *UI) finishStagedUpdates() {
	uiDest, coderDest, err := update.Destinations("", u.agentPath)
	if err != nil {
		return
	}
	seen := map[string]bool{}
	var dirs []string
	for _, d := range []string{dirOf(uiDest), dirOf(coderDest)} {
		if !seen[d] {
			seen[d] = true
			dirs = append(dirs, d)
		}
	}
	if staged := update.PendingStaged(dirs...); len(staged) > 0 {
		fmt.Printf("A staged update is waiting (%s). Quit and move it into place, or run :update again.\n\n",
			strings.Join(staged, ", "))
	}
}

func dirOf(dest string) string {
	if i := strings.LastIndexAny(dest, `/\`); i >= 0 {
		return dest[:i]
	}
	return "."
}

// showVersion prints this build, the agent it spawns, and the newest known
// release.
func (u *UI) showVersion() {
	fmt.Printf("kvit-coder-ui %s", u.bannerVersion())
	if u.commitHash != "" && u.commitHash != "dev" {
		fmt.Printf(" (commit %s", u.commitHash)
		if u.commitDate != "" && u.commitDate != "unknown" {
			fmt.Printf(" of %s", u.commitDate)
		}
		fmt.Printf(")")
	}
	fmt.Println()
	if agent, agentVer := u.agentVersion(); agent != "" {
		if agentVer != "" {
			fmt.Printf("agent: %s (%s)\n", agent, agentVer)
		} else {
			fmt.Printf("agent: %s\n", agent)
		}
	}
	u.takeFinishedCheck()
	switch st := update.LoadState(); {
	case st != nil && st.LatestTag != "" && update.NewerThan(u.bannerVersion(), st.LatestTag) && u.installedIs(st.LatestTag):
		fmt.Printf("latest release: %s — installed; :update restarts this window on it\n", st.LatestTag)
	case st != nil && st.LatestTag != "" && update.NewerThan(u.bannerVersion(), st.LatestTag):
		fmt.Printf("latest release: %s — update available, :update to install\n", st.LatestTag)
	case st != nil && st.LatestTag != "" && update.Compare(u.bannerVersion(), st.LatestTag) > 0:
		fmt.Printf("latest release: %s (this build is ahead of it)\n", st.LatestTag)
	case st != nil && st.LatestTag != "":
		fmt.Printf("latest release: %s (up to date)\n", st.LatestTag)
	default:
		fmt.Println("latest release: unknown (offline or not checked yet — :update --check)")
	}
	fmt.Println()
}

// agentVersion runs the agent's --version once, briefly, so :version shows
// whether the pair matches after an update.
func (u *UI) agentVersion() (string, string) {
	if u.agentPath == "" {
		return "", ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, u.agentPath, "--version")
	out, err := cmd.Output()
	if err != nil {
		return u.agentPath, ""
	}
	line := strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
	return u.agentPath, line
}

// handleUpdate runs :update [--check] [<tag>] [--apply].
//
// Typing :update is the request, so the latest release installs without a
// question. Only a downgrade (an older <tag>) asks first, and --apply skips
// that question too. Once the new build is on disk it returns true, which
// ends Run so that main can start that build on this session (see Restart).
func (u *UI) handleUpdate(args []string) bool {
	var checkOnly, apply bool
	var tag string
	for _, a := range args {
		switch {
		case a == "--check" || a == "check":
			checkOnly = true
		case a == "--apply" || a == "--yes" || a == "-y":
			apply = true
		case a == "--help" || a == "-h":
			fmt.Println("Usage: :update [--check] [<tag>] [--apply]")
			fmt.Println("  no args    install the latest release")
			fmt.Println("  --check    only report the latest release")
			fmt.Println("  <tag>      install a specific release (e.g. :update v0.5.0)")
			fmt.Println("  --apply    install an older release without asking")
			fmt.Println()
			return false
		case strings.HasPrefix(a, "-"):
			fmt.Printf("Unknown flag: %s (see :update --help)\n\n", a)
			return false
		default:
			if tag == "" {
				tag = update.NormalizeTag(a)
			}
		}
	}

	// :update says itself what it found or did. A background check still
	// in flight would otherwise print "Update available" after it, about
	// the version this window was started on.
	u.dropBackgroundCheck()

	if tag == "" {
		res, err := u.forceCheck()
		if err != nil {
			fmt.Printf("Could not check for updates: %v\n\n", err)
			return false
		}
		if checkOnly {
			u.printCheckResult(res)
			return false
		}
		if !res.Available {
			if update.Compare(res.Current, res.Latest) > 0 {
				fmt.Printf("This build (%s) is ahead of the latest release (%s); nothing to install.\n\n", res.Current, res.Latest)
			} else {
				fmt.Printf("Already up to date: %s is the latest release.\n\n", res.Latest)
			}
			return false
		}
		tag = res.Latest
	} else if checkOnly {
		fmt.Printf("Latest known release is not needed: installing %s.\n", tag)
	}

	current := u.bannerVersion()
	uiDest, coderDest, err := update.Destinations("", u.agentPath)
	if err != nil {
		fmt.Printf("Cannot update: %v\n\n", err)
		return false
	}
	// The files on disk can be newer than this window: an earlier :update
	// here, or one in another window, replaced them while this process kept
	// running the old build from memory.
	onDisk := installedRelease(uiDest, coderDest)
	switch installedState(tag, current, onDisk) {
	case runningTag:
		fmt.Printf("Already on %s.\n\n", tag)
		return false
	case installedTag:
		fmt.Printf("%s is already installed; this window is still running %s.\n", tag, current)
		return u.restartInto(uiDest, tag)
	}

	fmt.Printf("Installing %s for %s/%s:\n", tag, runtime.GOOS, runtime.GOARCH)
	fmt.Printf("  %s\n  %s\n", coderDest, uiDest)
	fmt.Printf("Release notes: %s\n", update.ReleaseURL(tag))
	if older := installedOrRunning(current, onDisk); !update.IsDevVersion(older) && update.Compare(older, tag) > 0 {
		fmt.Printf("%s is older than the installed %s (a downgrade).\n", tag, older)
		if !apply && !confirmStdin(fmt.Sprintf("Install %s?", tag)) {
			fmt.Println("Cancelled; nothing was changed.")
			fmt.Println()
			return false
		}
	}
	if !u.installUpdate(tag) {
		return false
	}
	return u.restartInto(uiDest, tag)
}

// restartInto arranges for main to start the UI at uiDest on this session
// once Run returns, and reports whether it did. Images staged for the next
// turn exist only in this process, so with any staged it says how to restart
// by hand instead of dropping them.
func (u *UI) restartInto(uiDest, tag string) bool {
	if n := len(u.pendingImages); n > 0 {
		fmt.Printf("Quit (:quit) and start the UI again to run %s. It was not restarted now because\n", tag)
		fmt.Printf("%d staged image(s) would be lost. The next turn already uses the new agent.\n\n", n)
		return false
	}
	fmt.Printf("Starting %s in this session...\n", tag)
	u.restartPath = uiDest
	u.restartArgs = u.relaunchArgs()
	return true
}

// Restart is the program and arguments that start the newly installed UI on
// this session, model and effort, set when :update ended Run. ok is false
// after an ordinary quit.
func (u *UI) Restart() (path string, args []string, ok bool) {
	return u.restartPath, u.restartArgs, u.restartPath != ""
}

// relaunchArgs is the command line for the new build: the same config,
// agent, session, model, effort and flags this window has now. The model
// goes by its row number in the catalog this window loaded, which the new
// process loads from the same files.
func (u *UI) relaunchArgs() []string {
	var args []string
	if u.configPath != "" {
		args = append(args, "-config", u.configPath)
	}
	if u.agentPath != "" {
		args = append(args, "-agent-path", u.agentPath)
	}
	if u.currentSession != "" {
		args = append(args, "-s", u.currentSession)
	}
	if len(u.models) > 0 {
		args = append(args, "-m", fmt.Sprintf("m%d", u.currentModel+1))
		if u.currentEffort != "" {
			args = append(args, "-e", u.currentEffort)
		}
	}
	if u.yolo {
		args = append(args, "-yolo")
	}
	if !u.structured {
		args = append(args, "-structured=false")
	}
	return args
}

// dropBackgroundCheck discards the startup check's result, whether it has
// arrived or not, and keeps the "Update available" line from printing later
// in this session.
func (u *UI) dropBackgroundCheck() {
	u.updateCh = nil
	u.updateNoted = true
}

// installedIs reports whether the binaries on disk are already tag.
func (u *UI) installedIs(tag string) bool {
	uiDest, coderDest, err := update.Destinations("", u.agentPath)
	if err != nil {
		return false
	}
	onDisk := installedRelease(uiDest, coderDest)
	return onDisk != "" && update.Compare(onDisk, tag) == 0
}

// installedRelease is the version both binaries on disk report through
// --version, or "" when either cannot be run or the two differ, in which
// case installing again is the repair.
func installedRelease(uiDest, coderDest string) string {
	ui := binaryVersion(uiDest)
	coder := binaryVersion(coderDest)
	if ui == "" || coder == "" || update.Compare(ui, coder) != 0 {
		return ""
	}
	return ui
}

// binaryVersion runs path --version and returns the version word of its
// first line ("kvit-coder-ui 0.7.7 (commit ...)" gives "0.7.7").
func binaryVersion(path string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return ""
	}
	return versionWord(string(out))
}

func versionWord(out string) string {
	line := strings.TrimSpace(strings.SplitN(out, "\n", 2)[0])
	fields := strings.Fields(line)
	if len(fields) < 2 || !strings.HasPrefix(fields[0], "kvit-coder") {
		return ""
	}
	return fields[1]
}

// installState says whether a release still has to be installed.
type installState int

const (
	// needsInstall: the files on disk are not the release, or cannot be read.
	needsInstall installState = iota
	// installedTag: the files on disk are the release, and this window still
	// runs an older build from memory.
	installedTag
	// runningTag: this window runs the release, and the files on disk are it
	// too or cannot be read.
	runningTag
)

// installedState compares tag with this window's version (running) and the
// installed one (onDisk, "" when unknown).
func installedState(tag, running, onDisk string) installState {
	switch {
	case onDisk != "" && update.Compare(onDisk, tag) == 0 && update.Compare(running, tag) != 0:
		return installedTag
	case update.Compare(running, tag) == 0 && (onDisk == "" || update.Compare(onDisk, tag) == 0):
		return runningTag
	}
	return needsInstall
}

// installedOrRunning is the version a downgrade is measured against: what
// is on disk when known, otherwise what this window runs.
func installedOrRunning(running, onDisk string) string {
	if onDisk != "" {
		return onDisk
	}
	return running
}

// forceCheck queries GitHub now, ignoring the interval cache (which it
// refreshes on success).
func (u *UI) forceCheck() (update.Result, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := update.Check(ctx, u.version)
	if err != nil {
		return update.Result{}, err
	}
	update.NoteCheck(res.Latest)
	return res, nil
}

func (u *UI) printCheckResult(res update.Result) {
	if res.Available {
		fmt.Println(u.updateNotice(res.Current, res.Latest))
	} else {
		fmt.Printf("Up to date: %s is the latest release.\n", res.Latest)
	}
	fmt.Println()
}

// installUpdate downloads, verifies and installs a release, and reports
// whether both binaries are now in place. A checksum failure aborts before
// anything is touched; the running UI keeps serving from memory either way.
func (u *UI) installUpdate(tag string) bool {
	uiDest, coderDest, err := update.Destinations("", u.agentPath)
	if err != nil {
		fmt.Printf("Cannot update: %v\n\n", err)
		return false
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	fmt.Printf("Downloading %s for %s/%s...\n", tag, runtime.GOOS, runtime.GOARCH)
	if err := update.InstallRelease(ctx, tag, coderDest, uiDest); err != nil {
		if pending, ok := err.(*update.Pending); ok {
			u.printPending(pending)
			return false
		}
		fmt.Printf("Update failed: %v\n\n", err)
		return false
	}
	update.NoteCheck(tag)
	fmt.Printf("Updated to %s.\n", tag)
	if runtime.GOOS == "windows" {
		fmt.Println("The previous binaries are kept as .old files; a later start removes them.")
	}
	return true
}

// printPending explains the Windows fallback: the files are verified and
// staged, but the running binaries would not release their lock.
func (u *UI) printPending(pending *update.Pending) {
	fmt.Println("The new files are downloaded and verified, but Windows would not")
	fmt.Println("release the running binaries. Quit the UI, then run:")
	for _, pr := range pending.Pairs {
		fmt.Printf("  move /Y %q %q\n", pr[0], pr[1])
	}
	fmt.Println("then start the UI again.")
	fmt.Println()
}

// confirmStdin asks a [y/N] question on stdout. Anything but y/yes,
// including EOF, declines.
func confirmStdin(prompt string) bool {
	fmt.Printf("%s [y/N]: ", prompt)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && len(line) == 0 {
		fmt.Println()
		return false
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}
