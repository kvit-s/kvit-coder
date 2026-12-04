package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kvit-s/kvit-coder/internal/config"
)

const authTestKey = "sk-auth-test-0123456789abcdefQRST"

// authFixture is a home directory, a config naming one model at a stand-in
// provider, and the provider: it accepts authTestKey on its model list and
// refuses any other key with the message OpenCode gave for an expired one.
type authFixture struct {
	home     string
	config   string
	server   *httptest.Server
	requests int
}

const expiredMessage = "This API key has expired. Create a new API key in OpenCode Console and replace it in your client or secret store."

func newAuthFixture(t *testing.T, handler http.HandlerFunc) *authFixture {
	t.Helper()
	f := &authFixture{home: t.TempDir()}
	if handler == nil {
		handler = func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/models" {
				http.NotFound(w, r)
				return
			}
			if r.Header.Get("Authorization") != "Bearer "+authTestKey {
				w.WriteHeader(http.StatusUnauthorized)
				fmt.Fprintf(w, `{"error":{"type":"authentication_error","message":%q}}`, expiredMessage)
				return
			}
			fmt.Fprint(w, `{"object":"list","data":[{"id":"test-model"}]}`)
		}
	}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.requests++
		handler(w, r)
	}))
	t.Cleanup(f.server.Close)
	t.Setenv("HOME", f.home)
	t.Setenv("USERPROFILE", f.home)
	t.Setenv("AUTH_TEST_KEY", "")
	f.config = filepath.Join(f.home, "config.yaml")
	body := fmt.Sprintf(`llm:
  model: other-model
  base_url: http://127.0.0.1:1/v1
models:
  - id: test
    name: Test model
    model: test-model
    base_url: %s/v1
    api_backend: responses
    api_key_env: AUTH_TEST_KEY
default_model: test
`, f.server.URL)
	if err := os.WriteFile(f.config, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	// The command finds the config the way a turn does when Kvit Works runs
	// it with no -config.
	t.Setenv("KVIT_CODER_CONFIG", f.config)
	return f
}

func (f *authFixture) saveKey(t *testing.T, key string) {
	t.Helper()
	if err := config.SaveCredential("AUTH_TEST_KEY", key); err != nil {
		t.Fatal(err)
	}
}

// statusJSON runs `kvit-coder auth status --json` and returns the object it
// printed, checking that it exits 0, prints exactly one JSON object with
// Claude Code's fields, and never prints the key.
func statusJSON(t *testing.T, timeout time.Duration, args ...string) map[string]any {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := authStatus(append([]string{"--json"}, args...), &stdout, &stderr, timeout)
	if code != 0 {
		t.Fatalf("exit %d, want 0; stderr: %s", code, stderr.String())
	}
	out := stdout.String()
	if strings.Count(strings.TrimSpace(out), "\n") != 0 {
		t.Errorf("stdout is not one line: %q", out)
	}
	var st map[string]any
	dec := json.NewDecoder(strings.NewReader(out))
	if err := dec.Decode(&st); err != nil {
		t.Fatalf("stdout is not a JSON object: %v: %q", err, out)
	}
	if dec.More() {
		t.Errorf("stdout has more than one JSON value: %q", out)
	}
	for _, k := range []string{"loggedIn", "authMethod", "provider", "email", "subscriptionType", "loginExpiresAt", "reason"} {
		if _, ok := st[k]; !ok {
			t.Errorf("field %q missing from %s", k, out)
		}
	}
	if _, ok := st["loggedIn"].(bool); !ok {
		t.Errorf("loggedIn is not a boolean: %s", out)
	}
	for _, k := range []string{"authMethod", "provider", "email", "subscriptionType", "loginExpiresAt", "reason"} {
		if _, ok := st[k].(string); !ok {
			t.Errorf("%s is not a string: %s", k, out)
		}
	}
	for _, part := range []string{authTestKey, authTestKey[:8], authTestKey[len(authTestKey)-4:]} {
		if strings.Contains(out+stderr.String(), part) {
			t.Errorf("output holds part of the key %q: %s %s", part, out, stderr.String())
		}
	}
	return st
}

func TestAuthStatusSignedIn(t *testing.T) {
	f := newAuthFixture(t, nil)
	f.saveKey(t, authTestKey)
	st := statusJSON(t, time.Second)
	if st["loggedIn"] != true || st["authMethod"] != "api-key" || st["reason"] != "" {
		t.Fatalf("status = %v, want signed in with an API key", st)
	}
	if st["model"] != "test-model" || st["provider"] != strings.TrimPrefix(f.server.URL, "http://") {
		t.Errorf("model %v, provider %v", st["model"], st["provider"])
	}
	if f.requests != 1 {
		t.Errorf("%d requests, want the one model-list request", f.requests)
	}
}

// A key exported in the environment is found as a turn finds it.
func TestAuthStatusKeyFromEnvironment(t *testing.T) {
	newAuthFixture(t, nil)
	t.Setenv("AUTH_TEST_KEY", authTestKey)
	if st := statusJSON(t, time.Second); st["loggedIn"] != true {
		t.Fatalf("status = %v, want signed in", st)
	}
}

func TestAuthStatusNoKey(t *testing.T) {
	f := newAuthFixture(t, nil)
	st := statusJSON(t, time.Second)
	if st["loggedIn"] != false || st["authMethod"] != "none" {
		t.Fatalf("status = %v, want not signed in with method none", st)
	}
	if r := st["reason"].(string); !strings.Contains(r, "no key") || !strings.Contains(r, "AUTH_TEST_KEY") {
		t.Errorf("reason %q should say there is no key in AUTH_TEST_KEY", r)
	}
	if f.requests != 0 {
		t.Errorf("%d requests sent with no key", f.requests)
	}
}

func TestAuthStatusKeyRefused(t *testing.T) {
	f := newAuthFixture(t, nil)
	f.saveKey(t, "sk-auth-test-expired-key-000000")
	st := statusJSON(t, time.Second)
	if st["loggedIn"] != false || st["authMethod"] != "api-key" {
		t.Fatalf("status = %v, want not signed in with an API key", st)
	}
	r := st["reason"].(string)
	if !strings.Contains(r, "refused") || !strings.Contains(r, expiredMessage) || !strings.Contains(r, "AUTH_TEST_KEY") {
		t.Errorf("reason %q should say the key in AUTH_TEST_KEY was refused, in the provider's words", r)
	}
	if strings.Contains(r, "expired-key-000000") {
		t.Errorf("reason holds the key: %q", r)
	}
}

func TestAuthStatusProviderDoesNotAnswer(t *testing.T) {
	release := make(chan struct{})
	f := newAuthFixture(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	defer close(release)
	f.saveKey(t, authTestKey)
	st := statusJSON(t, 200*time.Millisecond)
	if st["loggedIn"] != false || st["authMethod"] != "api-key" {
		t.Fatalf("status = %v, want not signed in", st)
	}
	if r := st["reason"].(string); !strings.Contains(r, "did not answer") {
		t.Errorf("reason %q should say the provider did not answer", r)
	}
}

// A configuration that cannot be read still gives the one object, and exit 0.
func TestAuthStatusNoConfiguration(t *testing.T) {
	newAuthFixture(t, nil)
	st := statusJSON(t, time.Second, "-config", filepath.Join(t.TempDir(), "missing.yaml"))
	if st["loggedIn"] != false || st["authMethod"] != "none" || st["reason"] == "" {
		t.Fatalf("status = %v", st)
	}
}

// -m picks the row as --model does for a turn.
func TestAuthStatusModelFlag(t *testing.T) {
	newAuthFixture(t, nil)
	if st := statusJSON(t, time.Second, "-m", "nonexistent-row"); st["loggedIn"] != false || !strings.Contains(st["reason"].(string), "could not be selected") {
		t.Fatalf("status = %v, want the model not selected", st)
	}
}

func TestAuthStatusText(t *testing.T) {
	f := newAuthFixture(t, nil)
	f.saveKey(t, authTestKey)
	var stdout, stderr bytes.Buffer
	if code := authStatus(nil, &stdout, &stderr, time.Second); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.HasPrefix(stdout.String(), "Signed in to ") {
		t.Errorf("text = %q", stdout.String())
	}
}

func TestAuthLoginSavesAnAcceptedKey(t *testing.T) {
	newAuthFixture(t, nil)
	var stdout, stderr bytes.Buffer
	code := authLogin(nil, strings.NewReader(authTestKey+"\n"), &stdout, &stderr, time.Second)
	if code != 0 {
		t.Fatalf("exit %d; stdout %s; stderr %s", code, stdout.String(), stderr.String())
	}
	if got := config.SavedKey("AUTH_TEST_KEY"); got != authTestKey {
		t.Errorf("saved key %q, want the key typed", got)
	}
	if !strings.Contains(stdout.String(), "Signed in") {
		t.Errorf("stdout = %q", stdout.String())
	}
	if strings.Contains(stdout.String()+stderr.String(), authTestKey) {
		t.Error("the key was printed")
	}
	// And the status agrees.
	if st := statusJSON(t, time.Second); st["loggedIn"] != true {
		t.Errorf("status after login = %v", st)
	}
}

func TestAuthLoginRefusedKeyIsNotSaved(t *testing.T) {
	f := newAuthFixture(t, nil)
	f.saveKey(t, authTestKey)
	var stdout, stderr bytes.Buffer
	code := authLogin(nil, strings.NewReader("sk-wrong-key-0000000000\n"), &stdout, &stderr, time.Second)
	if code != 1 {
		t.Fatalf("exit %d, want 1; stdout %s", code, stdout.String())
	}
	if got := config.SavedKey("AUTH_TEST_KEY"); got != authTestKey {
		t.Errorf("the refused key replaced the saved one: %q", got)
	}
	if !strings.Contains(stdout.String(), "Not saved") || !strings.Contains(stdout.String(), expiredMessage) {
		t.Errorf("stdout = %q", stdout.String())
	}
}

func TestAuthLoginEmptyInputSavesNothing(t *testing.T) {
	newAuthFixture(t, nil)
	var stdout, stderr bytes.Buffer
	if code := authLogin(nil, strings.NewReader(""), &stdout, &stderr, time.Second); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if config.SavedKey("AUTH_TEST_KEY") != "" {
		t.Error("a key was saved")
	}
}
