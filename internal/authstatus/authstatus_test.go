package authstatus

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/kvit-s/kvit-coder/internal/llm"
)

// TestMain gives the tests an empty home directory: a reason names where the
// key came from by reading ~/.kvit-coder/credentials.json, and the tests must
// not see the keys saved on the machine that runs them.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "kvit-authstatus-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("HOME", home)
	os.Setenv("USERPROFILE", home)
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}

const testKey = "sk-test-0123456789abcdefWXYZ"

// provider is a stand-in for a provider's model list: it answers with the
// status and body given, and records what it was sent.
type provider struct {
	server  *httptest.Server
	path    string
	auth    string
	headers http.Header
}

func newProvider(t *testing.T, status int, body string) *provider {
	t.Helper()
	p := &provider{}
	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.path = r.URL.Path
		p.auth = r.Header.Get("Authorization")
		p.headers = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(p.server.Close)
	return p
}

func target(base string) Target {
	return Target{
		BaseURL: base + "/v1",
		Backend: llm.BackendResponses,
		Model:   "test-model",
		Key:     testKey,
		KeyEnv:  "TEST_PROVIDER_KEY",
		Headers: map[string]string{"User-Agent": "kvit-coder", "x-opencode-session": "kvit-coder-abc"},
	}
}

// fields is the set of JSON keys a status prints.
func fields(t *testing.T, st Status) []string {
	t.Helper()
	data, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// The fields `claude auth status --json` prints, plus model, and nothing
// else, in every case.
var wantFields = []string{"authMethod", "email", "loggedIn", "loginExpiresAt", "model", "provider", "reason", "subscriptionType"}

func checkShape(t *testing.T, st Status) {
	t.Helper()
	if got := fields(t, st); strings.Join(got, ",") != strings.Join(wantFields, ",") {
		t.Errorf("JSON fields = %v, want %v", got, wantFields)
	}
	data, _ := json.Marshal(st)
	for _, part := range []string{testKey, testKey[:8], testKey[len(testKey)-4:]} {
		if strings.Contains(string(data), part) {
			t.Errorf("status holds part of the key %q: %s", part, data)
		}
	}
}

func TestCheckSignedIn(t *testing.T) {
	p := newProvider(t, 200, `{"object":"list","data":[{"id":"test-model"}]}`)
	st := Check(context.Background(), target(p.server.URL), time.Second)
	checkShape(t, st)
	if !st.LoggedIn || st.AuthMethod != MethodAPIKey || st.Reason != "" {
		t.Fatalf("status = %+v, want signed in with an API key and no reason", st)
	}
	if p.path != "/v1/models" {
		t.Errorf("request went to %q, want the model list /v1/models", p.path)
	}
	if p.auth != "Bearer "+testKey {
		t.Errorf("Authorization = %q, want the key as a bearer token", p.auth)
	}
	if p.headers.Get("x-opencode-session") != "kvit-coder-abc" {
		t.Errorf("the model's headers were not sent: %v", p.headers)
	}
	if st.Model != "test-model" || st.Provider == "" {
		t.Errorf("model %q, provider %q", st.Model, st.Provider)
	}
}

func TestCheckNoKey(t *testing.T) {
	t.Setenv("TEST_PROVIDER_KEY", "")
	p := newProvider(t, 200, `{"data":[]}`)
	tg := target(p.server.URL)
	tg.Key = ""
	st := Check(context.Background(), tg, time.Second)
	checkShape(t, st)
	if st.LoggedIn || st.AuthMethod != MethodNone {
		t.Fatalf("status = %+v, want not signed in, method none", st)
	}
	if !strings.Contains(st.Reason, "TEST_PROVIDER_KEY") || !strings.Contains(st.Reason, "no key") {
		t.Errorf("reason %q should say there is no key and name the variable", st.Reason)
	}
	if p.path != "" {
		t.Errorf("a request was sent with no key to check: %q", p.path)
	}

	tg.KeyEnv = ""
	st = Check(context.Background(), tg, time.Second)
	if st.LoggedIn || st.AuthMethod != MethodNone || !strings.Contains(st.Reason, "without a key") {
		t.Errorf("a model with no key variable: %+v", st)
	}
}

func TestCheckKeyRefused(t *testing.T) {
	const expired = "This API key has expired. Create a new API key in OpenCode Console and replace it in your client or secret store."
	p := newProvider(t, 401, `{"error":{"type":"authentication_error","message":"`+expired+`"}}`)
	st := Check(context.Background(), target(p.server.URL), time.Second)
	checkShape(t, st)
	if st.LoggedIn || st.AuthMethod != MethodAPIKey || !st.KeyRefused {
		t.Fatalf("status = %+v, want a refused API key", st)
	}
	if !strings.Contains(st.Reason, "refused") || !strings.Contains(st.Reason, expired) {
		t.Errorf("reason %q should say the key was refused, in the provider's words", st.Reason)
	}
	if !strings.Contains(st.Reason, "TEST_PROVIDER_KEY") {
		t.Errorf("reason %q should name the key's variable", st.Reason)
	}
}

// A provider that quotes the key it was sent, masked or not, does not get it
// into the reason.
func TestCheckRefusedKeyIsNotQuoted(t *testing.T) {
	for _, msg := range []string{
		"Incorrect API key provided: " + testKey + ".",
		"Incorrect API key provided: sk-test-****************WXYZ. You can find your API key at https://example.com.",
		"Invalid key '" + testKey[3:20] + "'",
	} {
		body, _ := json.Marshal(map[string]any{"error": map[string]string{"message": msg}})
		p := newProvider(t, 401, string(body))
		st := Check(context.Background(), target(p.server.URL), time.Second)
		checkShape(t, st)
		if !strings.Contains(st.Reason, "[key]") {
			t.Errorf("reason %q: the quoted key should be replaced by [key]", st.Reason)
		}
	}
}

func TestCheckProviderDoesNotAnswer(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() { close(release); server.Close() })

	start := time.Now()
	st := Check(context.Background(), target(server.URL), 200*time.Millisecond)
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("the check took %s with a 200ms limit", took)
	}
	checkShape(t, st)
	if st.LoggedIn || st.KeyRefused || st.AuthMethod != MethodAPIKey {
		t.Fatalf("status = %+v, want not signed in, key not refused", st)
	}
	if !strings.Contains(st.Reason, "did not answer within 200ms") {
		t.Errorf("reason %q should say the provider did not answer in time", st.Reason)
	}
}

func TestCheckProviderUnreachable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	st := Check(context.Background(), target("http://"+addr), time.Second)
	checkShape(t, st)
	if st.LoggedIn || st.KeyRefused || !strings.Contains(st.Reason, "could not be reached") {
		t.Fatalf("status = %+v, want a provider that could not be reached", st)
	}
}

func TestCheckOtherAnswers(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   string
	}{
		{404, `{"error":{"message":"Not Found"}}`, "HTTP 404"},
		{503, "<html><body>\n  Service Unavailable\n</body></html>", "HTTP 503"},
		{200, "<html>login</html>", "something other than a model list"},
	}
	for _, c := range cases {
		p := newProvider(t, c.status, c.body)
		st := Check(context.Background(), target(p.server.URL), time.Second)
		checkShape(t, st)
		if st.LoggedIn || st.KeyRefused || !strings.Contains(st.Reason, c.want) || !strings.Contains(st.Reason, "could not be checked") {
			t.Errorf("answer %d %q: status %+v, want the key not checked and %q", c.status, c.body, st, c.want)
		}
		if strings.Contains(st.Reason, "\n") {
			t.Errorf("reason has a line break: %q", st.Reason)
		}
	}
}

// The messages protocol's address stops before /v1, so its list is at
// /v1/models.
func TestCheckMessagesProtocol(t *testing.T) {
	p := newProvider(t, 200, `{"data":[]}`)
	tg := target(p.server.URL)
	tg.BaseURL = p.server.URL
	tg.Backend = llm.BackendMessages
	if st := Check(context.Background(), tg, time.Second); !st.LoggedIn {
		t.Fatalf("status = %+v", st)
	}
	if p.path != "/v1/models" {
		t.Errorf("request went to %q, want /v1/models", p.path)
	}
	if p.headers.Get("anthropic-version") == "" {
		t.Error("no anthropic-version header on a messages-protocol check")
	}
}

func TestProviderName(t *testing.T) {
	cases := map[string]string{
		"https://opencode.ai/zen/go/v1": "OpenCode Go",
		"https://opencode.ai/zen/go/":   "OpenCode Go",
		"https://opencode.ai/zen":       "OpenCode Zen",
		"https://opencode.ai/zen/v1":    "OpenCode Zen",
		"http://localhost:8080/v1":      "localhost:8080",
		"https://api.example.com/v1":    "api.example.com",
	}
	for base, want := range cases {
		if got := ProviderName(base); got != want {
			t.Errorf("ProviderName(%q) = %q, want %q", base, got, want)
		}
	}
}

func TestNotSignedInShape(t *testing.T) {
	st := NotSignedIn("no configuration was found")
	checkShape(t, st)
	if st.LoggedIn || st.AuthMethod != MethodNone || st.Reason == "" {
		t.Errorf("status = %+v", st)
	}
}
