package main

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These tests are about `kvit-coder decide`, against a local server in place
// of OpenCode.

const decideTestKey = "sk-decide-test-key"

// decideServer answers every request with status and body and keeps what it
// was sent.
type decideServer struct {
	*httptest.Server
	requests []*http.Request
	bodies   []string
}

func newDecideServer(t *testing.T, status int, body string) *decideServer {
	t.Helper()
	s := &decideServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ := io.ReadAll(r.Body)
		s.requests = append(s.requests, r)
		s.bodies = append(s.bodies, string(got))
		if status == http.StatusTemporaryRedirect {
			w.Header().Set("Location", "/elsewhere")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(s.Close)
	return s
}

// decideRun runs the command in this process with the test key set and no
// credentials.json.
func decideRun(t *testing.T, stdin string, timeout time.Duration, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("OPENCODE_API_KEY", decideTestKey)
	var out, errs bytes.Buffer
	code = runDecide(args, strings.NewReader(stdin), &out, &errs, timeout)
	return code, out.String(), errs.String()
}

// TestDecideSendsAndPrintsUnchanged: the request arrives byte for byte with
// the headers OpenCode wants, and the answer is printed byte for byte, down to
// its spacing, unknown fields and missing final newline.
func TestDecideSendsAndPrintsUnchanged(t *testing.T) {
	const request = "{\"model\": \"jev-1.16\",\n  \"state\": {\"task\": \"Fix a typo & <b>más</b>\"},  \"questions\": {}}\n\n"
	const answer = "{ \"answers\":{\"difficulty\":{\"value\":0.10}},\n\t\"opencode\": {\"allowance\": {\"x\": 1e-7}}, \"later\":\"<é>\" }"
	s := newDecideServer(t, http.StatusOK, answer)

	for _, base := range []string{s.URL + "/systemone/v1", s.URL + "/systemone/v1/"} {
		s.requests, s.bodies = nil, nil
		code, stdout, stderr := decideRun(t, request, decideTimeout, "--base-url", base)
		if code != 0 || stdout != answer || stderr != "" {
			t.Fatalf("exit %d, stdout %q, stderr %q; want exit 0 and %q", code, stdout, stderr, answer)
		}
		if len(s.requests) != 1 {
			t.Fatalf("%d requests, want 1", len(s.requests))
		}
		r := s.requests[0]
		if r.Method != http.MethodPost || r.URL.Path != "/systemone/v1/systemone" {
			t.Errorf("sent %s %s", r.Method, r.URL.Path)
		}
		if s.bodies[0] != request {
			t.Errorf("sent %q, want %q", s.bodies[0], request)
		}
		for name, want := range map[string]string{
			"Authorization":      "Bearer " + decideTestKey,
			"Content-Type":       "application/json",
			"User-Agent":         "kvit-coder",
			"X-Opencode-Session": "",
		} {
			if got := r.Header.Get(name); got != want {
				t.Errorf("%s is %q, want %q", name, got, want)
			}
		}
	}
}

// TestDecideFailures: whatever is not an answer ends in exit status 1, one
// line on standard error with the status and the server's message, nothing on
// standard output, one attempt, and no key.
func TestDecideFailures(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"refused key", 401, `{"type":"error","error":{"type":"AuthError","message":"Invalid API key."}}`,
			"HTTP 401: Invalid API key."},
		{"plan used up", 429, `{"type":"error","error":{"type":"GoUsageLimitError","message":"5-hour usage limit reached.\nResets in 2hr 13min."}}`,
			"HTTP 429: 5-hour usage limit reached. Resets in 2hr 13min."},
		{"key quoted by the server", 401, `{"error":{"message":"Invalid API key: ` + decideTestKey + `"}}`,
			"HTTP 401: Invalid API key: [key]"},
		{"key at the cut", 401, strings.Repeat("x", 470) + decideTestKey + strings.Repeat("y", 100),
			"HTTP 401: " + strings.Repeat("x", 470) + "[key]" + strings.Repeat("y", 15) + "…"},
		{"no message", 503, "", "HTTP 503: Service Unavailable"},
		{"redirect", 307, "", "HTTP 307: Temporary Redirect"},
		{"web page", 200, "<!doctype html>\n<p>hello</p>", "HTTP 200, but the answer is not JSON"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newDecideServer(t, c.status, c.body)
			code, stdout, stderr := decideRun(t, `{"model":"jev-1.16"}`, decideTimeout, "--base-url", s.URL)
			if want := "kvit-coder decide: " + c.want + "\n"; code != 1 || stdout != "" || stderr != want {
				t.Errorf("exit %d, stdout %q, stderr %q; want exit 1 and %q", code, stdout, stderr, want)
			}
			if len(s.requests) != 1 {
				t.Errorf("%d requests, want 1", len(s.requests))
			}
		})
	}
}

// TestDecideTimeLimit: the limit covers a server that never answers and one
// that stops half-way through its answer.
func TestDecideTimeLimit(t *testing.T) {
	for _, c := range []struct{ name, start string }{
		{"no answer", ""},
		{"half an answer", `{"answers":`},
	} {
		t.Run(c.name, func(t *testing.T) {
			release := make(chan struct{})
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if c.start != "" {
					_, _ = io.WriteString(w, c.start)
					w.(http.Flusher).Flush()
				}
				<-release
			}))
			defer s.Close()
			defer close(release)

			code, stdout, stderr := decideRun(t, `{}`, 200*time.Millisecond, "--base-url", s.URL)
			if want := "kvit-coder decide: no answer within 200ms\n"; code != 1 || stdout != "" || stderr != want {
				t.Errorf("exit %d, stdout %q, stderr %q; want exit 1 and %q", code, stdout, stderr, want)
			}
		})
	}
	if decideTimeout != 10*time.Second {
		t.Errorf("the command's own limit is %v, want 10s", decideTimeout)
	}
}

// TestDecideCommand runs the program itself, for what only a whole process
// shows: the key saved in credentials.json is the one used, a run without a
// key sends nothing, and neither text nor key is left in a file.
func TestDecideCommand(t *testing.T) {
	const answer = `{"answers":{"marker-answer":1}}`
	s := newDecideServer(t, http.StatusOK, answer)
	run := func(home, stdin string, args ...string) (int, string, string) {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^$", "--", "decide"}, args...)...)
		cmd.Dir = home
		cmd.Env = append(os.Environ(), "KVIT_CODER_RUN_MAIN=1", "HOME="+home, "USERPROFILE="+home, "KVIT_CODER_CONFIG=", "OPENCODE_API_KEY=")
		cmd.Stdin = strings.NewReader(stdin)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		var exitErr *exec.ExitError
		if err := cmd.Run(); err != nil && !errors.As(err, &exitErr) {
			t.Fatal(err)
		}
		return cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()
	}

	for _, c := range []struct {
		stdin  string
		args   []string
		code   int
		stderr string
	}{
		{`{}`, []string{"--base-url", s.URL}, 1, "there is no key for OpenCode Go"},
		{" \n", []string{"--base-url", s.URL}, 1, "there is no request on standard input"},
		{`{}`, []string{"--no-such-flag"}, 2, "no-such-flag"},
		{`{}`, []string{"jev-1.16"}, 2, `unexpected argument "jev-1.16"`},
		{"", []string{"--help"}, 0, "Usage: kvit-coder decide"},
	} {
		code, stdout, stderr := run(t.TempDir(), c.stdin, c.args...)
		if code != c.code || stdout != "" || !strings.Contains(stderr, c.stderr) {
			t.Errorf("decide %v: exit %d, stdout %q, stderr %q; want exit %d and %q", c.args, code, stdout, stderr, c.code, c.stderr)
		}
		if c.code == 1 && strings.Count(stderr, "\n") != 1 {
			t.Errorf("decide %v: stderr is not one line: %q", c.args, stderr)
		}
	}
	if len(s.requests) != 0 {
		t.Fatalf("%d requests were sent, want none", len(s.requests))
	}

	home := t.TempDir()
	saved := filepath.Join(home, ".kvit-coder", "credentials.json")
	if err := os.MkdirAll(filepath.Dir(saved), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(saved, []byte(`{"OPENCODE_API_KEY":"`+decideTestKey+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := run(home, `{"state":"marker-request"}`, "--base-url", s.URL)
	if code != 0 || stdout != answer || stderr != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if len(s.requests) != 1 || s.requests[0].Header.Get("Authorization") != "Bearer "+decideTestKey {
		t.Fatalf("the saved key was not sent once: %d requests", len(s.requests))
	}
	err := filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || path == saved {
			return err
		}
		t.Errorf("the command left the file %s", path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
