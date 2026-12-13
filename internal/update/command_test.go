package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests run `kvit-coder update` (RunCommand) against a stand-in for
// GitHub's release pages and read what a caller reads: the exit status, and
// the last line of standard output or, on failure, of standard error.

// fakeReleases serves /releases/latest as a redirect to the newest tag, and
// /releases/download/<tag>/ with each tag's archive and checksums.txt.
type fakeReleases struct {
	t        *testing.T
	latest   string
	archives map[string][]byte // tag → archive for this platform
	badSum   bool              // checksums.txt lists a wrong sum
	stall    bool              // the archive download never finishes

	mu        sync.Mutex
	downloads int
	srv       *httptest.Server
}

func newFakeReleases(t *testing.T, latest string, tags ...string) *fakeReleases {
	t.Helper()
	f := &fakeReleases{t: t, latest: latest, archives: map[string][]byte{}}
	for _, tag := range tags {
		f.archives[tag] = releaseArchive(t, "coder "+tag, "ui "+tag)
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	oldLatest, oldBase := latestPageURL, downloadBaseURL
	UseReleaseServer(f.srv.URL)
	t.Cleanup(func() { latestPageURL, downloadBaseURL = oldLatest, oldBase })
	return f
}

func (f *fakeReleases) serve(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch {
	case p == "/releases/latest":
		http.Redirect(w, r, "/releases/tag/"+f.latest, http.StatusFound)
	case strings.HasPrefix(p, "/releases/tag/"):
		fmt.Fprintln(w, "release page")
	case strings.HasPrefix(p, "/releases/download/"):
		rest := strings.TrimPrefix(p, "/releases/download/")
		tag, file, _ := strings.Cut(rest, "/")
		archive, ok := f.archives[tag]
		if !ok {
			http.NotFound(w, r)
			return
		}
		asset := AssetName(tag, runtime.GOOS, runtime.GOARCH)
		switch file {
		case "checksums.txt":
			sum := sha256.Sum256(archive)
			if f.badSum {
				sum = sha256.Sum256([]byte("something else"))
			}
			fmt.Fprintf(w, "%s  %s\n", hex.EncodeToString(sum[:]), asset)
		case asset:
			f.mu.Lock()
			f.downloads++
			f.mu.Unlock()
			if f.stall {
				w.Header().Set("Content-Length", fmt.Sprint(len(archive)))
				_, _ = w.Write(archive[:10])
				w.(http.Flusher).Flush()
				<-r.Context().Done()
				return
			}
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeReleases) downloadCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.downloads
}

// releaseArchive builds the archive a release has for this platform: a zip of
// the two .exe files on Windows, a tar.gz of the two programs elsewhere.
func releaseArchive(t *testing.T, coder, ui string) []byte {
	t.Helper()
	var buf bytes.Buffer
	names := BinaryNames(runtime.GOOS)
	files := []struct{ name, body string }{{names[0], coder}, {names[1], ui}, {"README.md", "docs"}}
	if runtime.GOOS == "windows" {
		zw := zip.NewWriter(&buf)
		for _, f := range files {
			w, err := zw.Create(f.name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte(f.body)); err != nil {
				t.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0755, Size: int64(len(f.body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// installDir is a folder holding the two programs as a release installs
// them, with the given contents; an empty ui leaves kvit-coder-ui out.
type installDir struct {
	dir, coder, ui string
}

func newInstallDir(t *testing.T, coder, ui string) installDir {
	t.Helper()
	// The record of the last check goes in the home folder.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	names := BinaryNames(runtime.GOOS)
	d := installDir{dir: t.TempDir()}
	d.coder = filepath.Join(d.dir, names[0])
	if err := os.WriteFile(d.coder, []byte(coder), 0755); err != nil {
		t.Fatal(err)
	}
	if ui != "" {
		d.ui = filepath.Join(d.dir, names[1])
		if err := os.WriteFile(d.ui, []byte(ui), 0755); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func (d installDir) contents(t *testing.T) (coder, ui string) {
	t.Helper()
	c, err := os.ReadFile(d.coder)
	if err != nil {
		t.Fatal(err)
	}
	if d.ui == "" {
		return string(c), ""
	}
	u, err := os.ReadFile(d.ui)
	if err != nil {
		t.Fatal(err)
	}
	return string(c), string(u)
}

type commandRun struct {
	code           int
	stdout, stderr string
}

func runCommand(t *testing.T, opts CommandOptions) commandRun {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := RunCommand(opts, &stdout, &stderr)
	return commandRun{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return lines[len(lines)-1]
}

func TestCommandInstallsNewest(t *testing.T) {
	f := newFakeReleases(t, "v0.7.7", "v0.7.7")
	d := newInstallDir(t, "old coder", "old ui")
	run := runCommand(t, CommandOptions{Current: "0.7.6", Executable: d.coder})
	if run.code != 0 {
		t.Fatalf("exit %d, stderr %q", run.code, run.stderr)
	}
	if got, want := lastLine(run.stdout), "Updated from v0.7.6 to v0.7.7."; got != want {
		t.Errorf("last line %q, want %q (stdout %q)", got, want, run.stdout)
	}
	if run.stderr != "" {
		t.Errorf("stderr %q, want nothing", run.stderr)
	}
	if coder, ui := d.contents(t); coder != "coder v0.7.7" || ui != "ui v0.7.7" {
		t.Errorf("installed %q and %q", coder, ui)
	}
	if st := LoadState(); st == nil || st.LatestTag != "v0.7.7" {
		t.Errorf("the check was not recorded: %+v", st)
	}
	if n := f.downloadCount(); n != 1 {
		t.Errorf("%d downloads, want 1", n)
	}
}

func TestCommandAlreadyNewest(t *testing.T) {
	f := newFakeReleases(t, "v0.7.7", "v0.7.7")
	d := newInstallDir(t, "old coder", "old ui")
	run := runCommand(t, CommandOptions{Current: "0.7.7", Executable: d.coder})
	if run.code != 0 {
		t.Fatalf("exit %d, stderr %q", run.code, run.stderr)
	}
	if got, want := lastLine(run.stdout), "Already up to date: v0.7.7 is the newest release."; got != want {
		t.Errorf("last line %q, want %q", got, want)
	}
	if coder, ui := d.contents(t); coder != "old coder" || ui != "old ui" {
		t.Errorf("files changed to %q and %q", coder, ui)
	}
	if n := f.downloadCount(); n != 0 {
		t.Errorf("%d downloads, want none", n)
	}
}

func TestCommandAheadOfNewest(t *testing.T) {
	newFakeReleases(t, "v0.7.7", "v0.7.7")
	d := newInstallDir(t, "old coder", "old ui")
	run := runCommand(t, CommandOptions{Current: "v0.7.7-4-gabc1234", Executable: d.coder})
	if run.code != 0 {
		t.Fatalf("exit %d, stderr %q", run.code, run.stderr)
	}
	if got := lastLine(run.stdout); !strings.Contains(got, "ahead of the newest release, v0.7.7; nothing was installed") {
		t.Errorf("last line %q", got)
	}
	if coder, _ := d.contents(t); coder != "old coder" {
		t.Errorf("coder changed to %q", coder)
	}
}

func TestCommandChecksumMismatch(t *testing.T) {
	f := newFakeReleases(t, "v0.7.7", "v0.7.7")
	f.badSum = true
	d := newInstallDir(t, "old coder", "old ui")
	run := runCommand(t, CommandOptions{Current: "0.7.6", Executable: d.coder})
	if run.code == 0 {
		t.Fatalf("exit 0 after a checksum mismatch; stdout %q", run.stdout)
	}
	if got, want := lastLine(run.stderr), "The download of v0.7.7 did not match its checksum, so nothing was installed."; got != want {
		t.Errorf("last stderr line %q, want %q", got, want)
	}
	if coder, ui := d.contents(t); coder != "old coder" || ui != "old ui" {
		t.Errorf("files changed to %q and %q", coder, ui)
	}
}

func TestCommandOffline(t *testing.T) {
	f := newFakeReleases(t, "v0.7.7", "v0.7.7")
	f.srv.Close()
	d := newInstallDir(t, "old coder", "old ui")
	run := runCommand(t, CommandOptions{Current: "0.7.6", Executable: d.coder})
	if run.code == 0 {
		t.Fatal("exit 0 with no network")
	}
	got := lastLine(run.stderr)
	if !strings.HasPrefix(got, "Could not read the newest release from GitHub: ") || !strings.HasSuffix(got, ".") {
		t.Errorf("last stderr line %q", got)
	}
	if strings.Contains(got, f.srv.URL) {
		t.Errorf("last stderr line names the URL: %q", got)
	}
}

func TestCommandDevBuild(t *testing.T) {
	f := newFakeReleases(t, "v0.7.7", "v0.7.7")
	d := newInstallDir(t, "old coder", "old ui")
	for _, current := range []string{"dev", "", "6a3ce8b"} {
		run := runCommand(t, CommandOptions{Current: current, Executable: d.coder})
		if run.code == 0 {
			t.Fatalf("%q: exit 0 for a build with no version", current)
		}
		got := lastLine(run.stderr)
		if !strings.Contains(got, "development build") || !strings.Contains(got, "kvit-coder update v0.7.7") {
			t.Errorf("%q: last stderr line %q", current, got)
		}
	}
	if n := f.downloadCount(); n != 0 {
		t.Errorf("%d downloads, want none", n)
	}
	// Naming the release installs it.
	run := runCommand(t, CommandOptions{Current: "dev", Tag: "v0.7.7", Executable: d.coder})
	if run.code != 0 {
		t.Fatalf("exit %d, stderr %q", run.code, run.stderr)
	}
	if got, want := lastLine(run.stdout), "Installed v0.7.7 in place of a development build."; got != want {
		t.Errorf("last line %q, want %q", got, want)
	}
}

func TestCommandInstallsTag(t *testing.T) {
	newFakeReleases(t, "v0.7.7", "v0.7.7", "v0.7.5")
	d := newInstallDir(t, "old coder", "old ui")
	run := runCommand(t, CommandOptions{Current: "0.7.7", Tag: "0.7.5", Executable: d.coder})
	if run.code != 0 {
		t.Fatalf("exit %d, stderr %q", run.code, run.stderr)
	}
	if got, want := lastLine(run.stdout), "Installed v0.7.5 in place of the newer v0.7.7."; got != want {
		t.Errorf("last line %q, want %q", got, want)
	}
	if coder, ui := d.contents(t); coder != "coder v0.7.5" || ui != "ui v0.7.5" {
		t.Errorf("installed %q and %q", coder, ui)
	}

	// The release already running is not downloaded again.
	run = runCommand(t, CommandOptions{Current: "0.7.5", Tag: "v0.7.5", Executable: d.coder})
	if run.code != 0 || lastLine(run.stdout) != "v0.7.5 is already installed." {
		t.Errorf("exit %d, last line %q", run.code, lastLine(run.stdout))
	}
}

func TestCommandTagWithoutRelease(t *testing.T) {
	newFakeReleases(t, "v0.7.7", "v0.7.7")
	d := newInstallDir(t, "old coder", "old ui")
	run := runCommand(t, CommandOptions{Current: "0.7.7", Tag: "v9.9.9", Executable: d.coder})
	if run.code == 0 {
		t.Fatal("exit 0 for a release that does not exist")
	}
	want := fmt.Sprintf("GitHub has no v9.9.9 release for %s/%s, so nothing was installed.", runtime.GOOS, runtime.GOARCH)
	if got := lastLine(run.stderr); got != want {
		t.Errorf("last stderr line %q, want %q", got, want)
	}
}

func TestCommandFolderNotWritable(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder this user cannot write")
	}
	f := newFakeReleases(t, "v0.7.7", "v0.7.7")
	d := newInstallDir(t, "old coder", "old ui")
	if err := os.Chmod(d.dir, 0555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(d.dir, 0755) })
	run := runCommand(t, CommandOptions{Current: "0.7.6", Executable: d.coder})
	if run.code == 0 {
		t.Fatal("exit 0 when the folder cannot be written")
	}
	want := fmt.Sprintf("kvit-coder cannot write to %s (permission denied), so nothing was installed.", d.dir)
	if got := lastLine(run.stderr); got != want {
		t.Errorf("last stderr line %q, want %q", got, want)
	}
	if n := f.downloadCount(); n != 0 {
		t.Errorf("%d downloads before finding the folder read-only, want none", n)
	}
}

func TestCommandDownloadTimeout(t *testing.T) {
	f := newFakeReleases(t, "v0.7.7", "v0.7.7")
	f.stall = true
	d := newInstallDir(t, "old coder", "old ui")
	run := runCommand(t, CommandOptions{Current: "0.7.6", Executable: d.coder, Timeout: time.Second})
	if run.code == 0 {
		t.Fatal("exit 0 after a download that never finished")
	}
	if got, want := lastLine(run.stderr), "The download of v0.7.7 did not finish within 1 second, so nothing was installed."; got != want {
		t.Errorf("last stderr line %q, want %q", got, want)
	}
	if coder, ui := d.contents(t); coder != "old coder" || ui != "old ui" {
		t.Errorf("files changed to %q and %q", coder, ui)
	}
}

// TestCommandWithoutUI updates an install that has the agent alone, and adds
// no kvit-coder-ui to it.
func TestCommandWithoutUI(t *testing.T) {
	newFakeReleases(t, "v0.7.7", "v0.7.7")
	d := newInstallDir(t, "old coder", "")
	run := runCommand(t, CommandOptions{Current: "0.7.6", Executable: d.coder})
	if run.code != 0 {
		t.Fatalf("exit %d, stderr %q", run.code, run.stderr)
	}
	if !strings.Contains(run.stdout, "only kvit-coder is updated") {
		t.Errorf("stdout does not say the UI is missing: %q", run.stdout)
	}
	if coder, _ := d.contents(t); coder != "coder v0.7.7" {
		t.Errorf("coder = %q", coder)
	}
	if _, err := os.Stat(filepath.Join(d.dir, BinaryNames(runtime.GOOS)[1])); !os.IsNotExist(err) {
		t.Errorf("the update added kvit-coder-ui (%v)", err)
	}
}

// TestCommandThroughShortName starts the agent as kc, a symlink, and finds
// the files behind it.
func TestCommandThroughShortName(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the short names are hard links on Windows; TestInstallWindowsShortNames covers them")
	}
	newFakeReleases(t, "v0.7.7", "v0.7.7")
	d := newInstallDir(t, "old coder", "old ui")
	bin := t.TempDir()
	kc := filepath.Join(bin, "kc")
	if err := os.Symlink(d.coder, kc); err != nil {
		t.Fatal(err)
	}
	run := runCommand(t, CommandOptions{Current: "0.7.6", Executable: kc})
	if run.code != 0 {
		t.Fatalf("exit %d, stderr %q", run.code, run.stderr)
	}
	if coder, ui := d.contents(t); coder != "coder v0.7.7" || ui != "ui v0.7.7" {
		t.Errorf("installed %q and %q", coder, ui)
	}
	if target, err := os.Readlink(kc); err != nil || target != d.coder {
		t.Errorf("kc points at %q (%v), want %q", target, err, d.coder)
	}
}

func TestCommandCheck(t *testing.T) {
	f := newFakeReleases(t, "v0.7.7", "v0.7.7")
	newInstallDir(t, "old coder", "old ui")

	run := runCommand(t, CommandOptions{Current: "0.7.6", CheckOnly: true, JSON: true})
	if run.code != 0 {
		t.Fatalf("exit %d, stderr %q", run.code, run.stderr)
	}
	if got, want := strings.TrimSpace(run.stdout), `{"current":"0.7.6","latest":"v0.7.7","available":true}`; got != want {
		t.Errorf("--check --json printed %s, want %s", got, want)
	}

	run = runCommand(t, CommandOptions{Current: "0.7.6", CheckOnly: true})
	if run.code != 0 || lastLine(run.stdout) != "v0.7.7 is newer than this build (v0.7.6); kvit-coder update installs it." {
		t.Errorf("exit %d, last line %q", run.code, lastLine(run.stdout))
	}
	run = runCommand(t, CommandOptions{Current: "0.7.7", CheckOnly: true})
	if run.code != 0 || lastLine(run.stdout) != "Already up to date: v0.7.7 is the newest release." {
		t.Errorf("exit %d, last line %q", run.code, lastLine(run.stdout))
	}
	if n := f.downloadCount(); n != 0 {
		t.Errorf("--check downloaded %d archives", n)
	}

	f.srv.Close()
	run = runCommand(t, CommandOptions{Current: "0.7.6", CheckOnly: true, JSON: true})
	if run.code == 0 || run.stdout != "" {
		t.Errorf("offline --check: exit %d, stdout %q", run.code, run.stdout)
	}
}

// TestCommandFinishesStagedUpdate: a Windows update that could not move its
// files into place leaves them as .new. Run again on the release it was
// installing, the command installs it again rather than saying it is done.
func TestCommandFinishesStagedUpdate(t *testing.T) {
	f := newFakeReleases(t, "v0.7.7", "v0.7.7")
	d := newInstallDir(t, "coder v0.7.7", "old ui")
	if err := os.WriteFile(d.ui+".new", []byte("staged ui"), 0600); err != nil {
		t.Fatal(err)
	}
	run := runCommand(t, CommandOptions{Current: "0.7.7", Executable: d.coder})
	if run.code != 0 {
		t.Fatalf("exit %d, stderr %q", run.code, run.stderr)
	}
	if !strings.Contains(run.stdout, "left "+d.ui+".new staged") {
		t.Errorf("stdout does not name the staged file: %q", run.stdout)
	}
	if got, want := lastLine(run.stdout), "Installed v0.7.7 again."; got != want {
		t.Errorf("last line %q, want %q", got, want)
	}
	if _, ui := d.contents(t); ui != "ui v0.7.7" {
		t.Errorf("ui = %q", ui)
	}
	if n := f.downloadCount(); n != 1 {
		t.Errorf("%d downloads, want 1", n)
	}
}

func TestKnowsVersion(t *testing.T) {
	for _, v := range []string{"0.7.6", "v0.7.6", "v0.7.6-3-gabc1234-dirty", "1.0"} {
		if !knowsVersion(v) {
			t.Errorf("knowsVersion(%q) = false", v)
		}
	}
	for _, v := range []string{"", "dev", "unknown", "6a3ce8b", "v1"} {
		if knowsVersion(v) {
			t.Errorf("knowsVersion(%q) = true", v)
		}
	}
	if got := humanDuration(DefaultCommandTimeout); got != "4 minutes 30 seconds" {
		t.Errorf("humanDuration = %q", got)
	}
}
