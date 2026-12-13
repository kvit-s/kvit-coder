package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/kvit-s/kvit-coder/internal/update"
)

func TestRunUpdateArguments(t *testing.T) {
	cases := []struct {
		args []string
		code int
		out  string // in stdout when code is 0, in stderr otherwise
	}{
		{[]string{"--help"}, 0, "Usage: kvit-coder update [<tag>]"},
		{[]string{"help"}, 0, "Usage: kvit-coder update [<tag>]"},
		{[]string{"--force"}, 2, "unknown flag --force"},
		{[]string{"v0.7.6", "v0.7.7"}, 2, "one release at a time"},
		{[]string{"--json"}, 2, "--json goes with --check"},
		{[]string{"v0.7.7", "--check"}, 2, "it takes no tag"},
	}
	for _, c := range cases {
		var stdout, stderr bytes.Buffer
		code := runUpdate(c.args, &stdout, &stderr)
		if code != c.code {
			t.Errorf("%v: exit %d, want %d (stderr %q)", c.args, code, c.code, stderr.String())
		}
		where := stdout.String()
		if c.code != 0 {
			where = stderr.String()
		}
		if !strings.Contains(where, c.out) {
			t.Errorf("%v: output %q does not contain %q", c.args, where, c.out)
		}
	}
}

// TestUpdateCommandEndToEnd runs `kc update` as Kvit Works runs it: a
// separate process with standard input not a terminal, nobody to answer, the
// home folder as its working folder, and a `kvit-coder acp` started from the
// same file still running. The program is a copy of this test binary, which
// runs main (TestMain), so the copy is what gets replaced.
func TestUpdateCommandEndToEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("this suite runs on unix (.github/workflows/test.yml); the Windows swap is covered in internal/update")
	}
	const newCoder = "#!/bin/sh\necho kvit-coder 9.9.9\n"
	srv := fakeGitHub(t, "v9.9.9", map[string]string{"kvit-coder": newCoder, "kvit-coder-ui": "new ui"})

	bin := t.TempDir()
	coder := filepath.Join(bin, "kvit-coder")
	copyExecutable(t, os.Args[0], coder)
	if err := os.WriteFile(filepath.Join(bin, "kvit-coder-ui"), []byte("old ui"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("kvit-coder", filepath.Join(bin, "kc")); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	env := append(os.Environ(), "KVIT_CODER_RUN_MAIN=1", "HOME="+home, "KVIT_CODER_CONFIG=",
		"KVIT_CODER_TEST_RELEASES="+srv.URL, "KVIT_CODER_TEST_VERSION=0.7.6")

	// An ACP agent started from the file the update replaces.
	acpCmd := exec.Command(coder, "-test.run=^$", "--", "acp", "-log", "")
	acpCmd.Env, acpCmd.Dir = env, home
	acpIn, err := acpCmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	acpOut, err := acpCmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var acpErr bytes.Buffer
	acpCmd.Stderr = &acpErr
	if err := acpCmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = acpCmd.Process.Kill(); _ = acpCmd.Wait() })
	replies := bufio.NewReader(acpOut)
	initialize := func(id int) {
		t.Helper()
		fmt.Fprintf(acpIn, `{"jsonrpc":"2.0","id":%d,"method":"initialize","params":{"protocolVersion":1}}`+"\n", id)
		line, err := readLineWithin(replies, 10*time.Second)
		if err != nil {
			t.Fatalf("acp gave no answer to initialize %d: %v (stderr %q)", id, err, acpErr.String())
		}
		var reply struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal([]byte(line), &reply); err != nil || reply.ID != id || reply.Result == nil {
			t.Fatalf("acp answered initialize %d with %q (%v)", id, line, err)
		}
	}
	initialize(1)

	upd := exec.Command(filepath.Join(bin, "kc"), "-test.run=^$", "--", "update")
	upd.Env, upd.Dir = env, home // Stdin nil: the null device, not a terminal
	var stdout, stderr bytes.Buffer
	upd.Stdout, upd.Stderr = &stdout, &stderr
	if err := upd.Run(); err != nil {
		t.Fatalf("kc update: %v\nstdout %q\nstderr %q", err, stdout.String(), stderr.String())
	}
	lines := strings.Split(strings.TrimRight(stdout.String(), "\n"), "\n")
	if got, want := lines[len(lines)-1], "Updated from v0.7.6 to v9.9.9."; got != want {
		t.Errorf("last line %q, want %q (stdout %q)", got, want, stdout.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr %q, want nothing", stderr.String())
	}
	if data, _ := os.ReadFile(coder); string(data) != newCoder {
		t.Errorf("kvit-coder was not replaced (%d bytes)", len(data))
	}
	if data, _ := os.ReadFile(filepath.Join(bin, "kvit-coder-ui")); string(data) != "new ui" {
		t.Errorf("kvit-coder-ui = %q", data)
	}
	if target, err := os.Readlink(filepath.Join(bin, "kc")); err != nil || target != "kvit-coder" {
		t.Errorf("kc points at %q (%v)", target, err)
	}

	// The agent that was running keeps working, and the next start runs the
	// new build.
	initialize(2)
	out, err := exec.Command(filepath.Join(bin, "kc")).Output()
	if err != nil || string(out) != "kvit-coder 9.9.9\n" {
		t.Errorf("the next start printed %q (%v)", out, err)
	}
	_ = acpIn.Close()
}

// fakeGitHub serves one release as GitHub lays it out: /releases/latest
// redirects to its tag, and /releases/download/<tag>/ has the archive for
// this platform and checksums.txt.
func fakeGitHub(t *testing.T, tag string, files map[string]string) *httptest.Server {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	archive := buf.Bytes()
	sum := sha256.Sum256(archive)
	asset := update.AssetName(tag, runtime.GOOS, runtime.GOARCH)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			http.Redirect(w, r, "/releases/tag/"+tag, http.StatusFound)
		case "/releases/tag/" + tag:
			fmt.Fprintln(w, "release page")
		case "/releases/download/" + tag + "/checksums.txt":
			fmt.Fprintf(w, "%s  %s\n", hex.EncodeToString(sum[:]), asset)
		case "/releases/download/" + tag + "/" + asset:
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func copyExecutable(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

func readLineWithin(r *bufio.Reader, d time.Duration) (string, error) {
	type result struct {
		line string
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		line, err := r.ReadString('\n')
		ch <- result{line, err}
	}()
	select {
	case res := <-ch:
		return res.line, res.err
	case <-time.After(d):
		return "", fmt.Errorf("no line within %s", d)
	}
}
