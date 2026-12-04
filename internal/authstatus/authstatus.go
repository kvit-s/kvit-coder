// Package authstatus answers whether kvit-coder is signed in to the provider
// of the model a turn would use: whether the configuration gives that model a
// key, and whether the provider accepts the key now. It asks with the
// cheapest request that needs the key, GET <base_url>/models, so no turn runs
// and no tokens are spent.
//
// `kvit-coder auth status` prints the answer as one JSON object, which Kvit
// Works reads for its table of agent sign-ins; `kvit-coder auth login` uses
// the same check on a key the person types before saving it.
package authstatus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/kvit-s/kvit-coder/internal/config"
	"github.com/kvit-s/kvit-coder/internal/llm"
	"github.com/kvit-s/kvit-coder/internal/modelsetup"
)

// Timeout bounds the one request a check makes.
const Timeout = 10 * time.Second

// The values of Status.AuthMethod.
const (
	// MethodAPIKey is a key sent as "Authorization: Bearer", the only way
	// kvit-coder signs in to a provider.
	MethodAPIKey = "api-key"
	// MethodNone is no key at all.
	MethodNone = "none"
)

// Status is what `kvit-coder auth status --json` prints. The JSON names of
// the first seven fields are the ones `claude auth status --json` uses, so
// Kvit Works reads both programs' answers with one reader. Every field is
// always present; the ones a provider does not report are empty strings.
type Status struct {
	// LoggedIn is true only when the model has a key and the provider
	// accepted it in the request just made.
	LoggedIn bool `json:"loggedIn"`
	// AuthMethod is MethodAPIKey when there is a key to send, MethodNone
	// when there is not.
	AuthMethod string `json:"authMethod"`
	// Provider names who serves the model: the name kvit-coder-ui's :setup
	// gives a provider it knows ("OpenCode Go"), else the host of the
	// model's address ("localhost:8080").
	Provider string `json:"provider"`
	// Email, SubscriptionType and LoginExpiresAt (ISO 8601, UTC) are for
	// providers that report them. The providers kvit-coder knows report
	// none of them in answer to a key, so they are empty.
	Email            string `json:"email"`
	SubscriptionType string `json:"subscriptionType"`
	LoginExpiresAt   string `json:"loginExpiresAt"`
	// Reason says in one sentence why LoggedIn is false; empty when it is
	// true. It never holds the key or any part of it.
	Reason string `json:"reason"`

	// Model is the model the check was made for, as the endpoint knows it.
	// Not one of Claude Code's fields.
	Model string `json:"model"`

	// KeyRefused is set when the provider answered 401 or 403: the key is
	// wrong or has expired, as opposed to not checked at all.
	KeyRefused bool `json:"-"`
}

// Target is the model whose sign-in is checked: everything about it a
// request to its provider needs.
type Target struct {
	BaseURL string
	// Backend is the protocol: llm.BackendChatCompletions, BackendResponses
	// or BackendMessages. The messages protocol's address stops before /v1.
	Backend string
	Model   string
	// Key is the key to send; KeyEnv is the variable name the
	// configuration reads it from, which names it in a reason.
	Key, KeyEnv string
	// Headers are the model's request headers (llm.headers with its row's
	// laid over them), sent on the check as on every request, because a
	// gateway may route or refuse by them.
	Headers map[string]string
}

// TargetOf is the model a turn would use with this configuration, after
// ApplyModel has made the chosen row the active one.
func TargetOf(cfg *config.Config) Target {
	return Target{
		BaseURL: cfg.LLM.BaseURL,
		Backend: cfg.LLM.APIBackend,
		Model:   cfg.LLM.Model,
		Key:     cfg.LLM.APIKey,
		KeyEnv:  cfg.LLM.APIKeyEnv,
		Headers: cfg.LLMHeaders(),
	}
}

// ProviderName is Status.Provider for a model at this address.
func ProviderName(baseURL string) string {
	if p, ok := modelsetup.HostedAt(baseURL); ok {
		return p.Name
	}
	if u, err := url.Parse(strings.TrimSpace(baseURL)); err == nil && u.Host != "" {
		return u.Host
	}
	return strings.TrimSpace(baseURL)
}

// NotSignedIn is the status for a configuration that could not be read far
// enough to find a model, with the reason given.
func NotSignedIn(reason string) Status {
	return Status{AuthMethod: MethodNone, Reason: reason}
}

// Check asks the provider whether it accepts the target's key, waiting at
// most timeout for the answer.
func Check(ctx context.Context, t Target, timeout time.Duration) Status {
	st := check(ctx, t, timeout)
	st.Reason = scrub(st.Reason, t.Key)
	return st
}

func check(ctx context.Context, t Target, timeout time.Duration) Status {
	st := Status{
		AuthMethod: MethodAPIKey,
		Provider:   ProviderName(t.BaseURL),
		Model:      t.Model,
	}
	if t.Key == "" {
		st.AuthMethod = MethodNone
		st.Reason = noKeyReason(t.KeyEnv)
		return st
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	listURL := ModelsURL(t.BaseURL, t.Backend)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, listURL, nil)
	if err != nil {
		st.Reason = fmt.Sprintf("the model's address %q is not one a request can be sent to: %v", t.BaseURL, err)
		return st
	}
	for k, v := range t.Headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Authorization", "Bearer "+t.Key)
	if t.Backend == llm.BackendMessages {
		req.Header.Set("anthropic-version", "2023-06-01")
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			st.Reason = fmt.Sprintf("the provider did not answer within %s at %s", timeout.Round(time.Millisecond), listURL)
		} else {
			st.Reason = fmt.Sprintf("the provider could not be reached: %v", unwrapURLError(err))
		}
		return st
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		st.Reason = fmt.Sprintf("the provider's answer at %s broke off: %v", listURL, err)
		return st
	}

	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		st.KeyRefused = true
		st.Reason = fmt.Sprintf("the provider refused %s (HTTP %d): %s", keyDescription(t.KeyEnv), resp.StatusCode, oneLine(llm.ProviderMessage(body)))
	case resp.StatusCode != http.StatusOK:
		st.Reason = fmt.Sprintf("the key could not be checked: the provider answered HTTP %d at %s: %s", resp.StatusCode, listURL, oneLine(llm.ProviderMessage(body)))
	case !json.Valid(body):
		// A 200 that is not JSON is a login page or a proxy's, not the
		// provider's model list, and says nothing about the key.
		st.Reason = fmt.Sprintf("the key could not be checked: %s answered with something other than a model list", listURL)
	default:
		st.LoggedIn = true
	}
	return st
}

// ModelsURL is where a model's provider lists its models: <base>/models, or
// <base>/v1/models for the messages protocol, whose address stops before
// /v1 because the client adds /v1/messages itself.
func ModelsURL(baseURL, backend string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if backend == llm.BackendMessages {
		return base + "/v1/models"
	}
	return base + "/models"
}

// noKeyReason says why there is no key to send.
func noKeyReason(keyEnv string) string {
	if keyEnv == "" {
		return "the model is set up without a key (its configuration names no api_key_env), so there is nothing to sign in with"
	}
	return fmt.Sprintf("there is no key: none is saved under %[1]s in ~/.kvit-coder/credentials.json, and $%[1]s is not set", keyEnv)
}

// keyDescription names where the key that was sent came from, in the
// words a person would look for it by.
func keyDescription(keyEnv string) string {
	switch {
	case keyEnv == "":
		return "the key written in the configuration as api_key"
	case config.SavedKey(keyEnv) != "":
		return "the key saved under " + keyEnv + " in ~/.kvit-coder/credentials.json"
	case os.Getenv(keyEnv) != "":
		return "the key in $" + keyEnv
	}
	return "the key for " + keyEnv
}

// unwrapURLError drops the "Get <url>:" net/http puts in front of a network
// error when the reason already says what failed, keeping the address.
func unwrapURLError(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Sprintf("%v (%s)", ue.Err, ue.URL)
	}
	return err.Error()
}

// oneLine collapses an error answer to one line of at most 300 bytes, so an
// HTML error page or a long JSON body still gives a one-sentence reason.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	const max = 300
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}

// scrub removes the key, and anything in text that looks like a part of
// it, from text. A provider's error answer can quote the key it was sent:
// OpenAI's says "Incorrect API key provided: sk-proj-****…abcd". A word is
// taken out when the key contains it, or when it begins with the key's
// first eight characters or ends with its last four, which is how a masked
// copy shows a key.
func scrub(text, key string) string {
	if key == "" || text == "" {
		return text
	}
	text = strings.ReplaceAll(text, key, "[key]")
	isEdge := func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("-_*.•…", r))
	}
	words := strings.Fields(text)
	changed := false
	for i, w := range words {
		core := strings.TrimFunc(w, isEdge)
		core = strings.TrimRight(core, ".")
		if core == "" || core == "[key]" {
			continue
		}
		if looksLikeKeyPart(core, key) {
			words[i] = strings.Replace(w, core, "[key]", 1)
			changed = true
		}
	}
	if !changed {
		return text
	}
	// Rejoining with single spaces is what oneLine does to the reason
	// anyway.
	return strings.Join(words, " ")
}

func looksLikeKeyPart(word, key string) bool {
	if len(word) >= 8 && strings.Contains(key, word) {
		return true
	}
	if len(key) >= 16 && len(word) >= 8 {
		if strings.HasPrefix(word, key[:8]) || strings.HasSuffix(word, key[len(key)-4:]) {
			return true
		}
	}
	return false
}
