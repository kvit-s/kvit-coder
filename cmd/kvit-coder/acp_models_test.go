package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kvit-s/kvit-coder/internal/config"
	"github.com/kvit-s/kvit-coder/internal/llm"
	"github.com/kvit-s/kvit-coder/internal/modelsetup"
	"github.com/kvit-s/kvit-coder/internal/ui"
)

// These tests are about the model setting of `kvit-coder acp` offering what
// the hosted providers serve, and adding a model when a client picks it. The
// providers are a stand-in server (providerStub) put in place of OpenCode's
// two gateways and of models.dev, so nothing leaves the machine.

// providerStub answers as OpenCode Go and OpenCode Zen do, under /go/v1 and
// /zen/v1: GET …/models gives the provider's model list and a POST to
// …/chat/completions answers with a short reply. broken-model is refused
// over every protocol. GET /models-dev.json is testdata/models-dev.json.
type providerStub struct {
	t      *testing.T
	server *httptest.Server

	mu sync.Mutex
	// hold, when set, is waited on before a GET is answered.
	hold chan struct{}
	gets map[string]int
	auth map[string]string
	// posts are the bodies of the POSTs, each with its path under "_path".
	posts []map[string]any
}

var stubLists = map[string][]map[string]any{
	"go": {
		{"id": "glm-5.3", "type": "chat", "modalities": map[string]any{"output": []string{"text"}}},
		{"id": "kimi-k3"},
		{"id": "minimax-m3"},
		{"id": "old-model"},
		{"id": "gemini-4"},
		{"id": "bge-m3", "type": "embedding", "modalities": map[string]any{"output": []string{"embedding"}}},
		{"id": "whisper-large-v3", "type": "transcription", "modalities": map[string]any{"output": []string{"text"}}},
		{"id": "mystery-model"},
		{"id": "broken-model"},
		{"id": "deepseek-v4.1-flash"},
	},
	"zen": {{"id": "big-pickle"}},
}

func newProviderStub(t *testing.T) *providerStub {
	p := &providerStub{t: t, gets: map[string]int{}, auth: map[string]string{}}
	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet {
			p.mu.Lock()
			p.gets[req.URL.Path]++
			p.auth[req.URL.Path] = req.Header.Get("Authorization")
			hold := p.hold
			p.mu.Unlock()
			if hold != nil {
				select {
				case <-hold:
				case <-req.Context().Done():
					return
				}
			}
			switch req.URL.Path {
			case "/models-dev.json":
				http.ServeFile(w, req, filepath.Join("testdata", "models-dev.json"))
			case "/go/v1/models":
				_ = json.NewEncoder(w).Encode(map[string]any{"data": stubLists["go"]})
			case "/zen/v1/models":
				_ = json.NewEncoder(w).Encode(map[string]any{"data": stubLists["zen"]})
			default:
				http.NotFound(w, req)
			}
			return
		}
		var body map[string]any
		_ = json.NewDecoder(req.Body).Decode(&body)
		if body == nil {
			body = map[string]any{}
		}
		body["_path"] = req.URL.Path
		p.mu.Lock()
		p.posts = append(p.posts, body)
		p.mu.Unlock()
		if body["model"] == "broken-model" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"broken-model is not served here"}}`)
			return
		}
		if !strings.HasSuffix(req.URL.Path, "/chat/completions") {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(textReply("OK"))
	}))
	t.Cleanup(p.server.Close)
	return p
}

// install puts the stub in place of the hosted providers and of models.dev,
// with keys read from TEST_GO_KEY and TEST_ZEN_KEY.
func (p *providerStub) install(t *testing.T) {
	t.Helper()
	providers, catalogURL := modelsetup.Providers, modelsetup.CatalogURL
	t.Cleanup(func() { modelsetup.Providers, modelsetup.CatalogURL = providers, catalogURL })
	url := p.server.URL
	headers := []string{"User-Agent=kvit-coder"}
	modelsetup.Providers = []modelsetup.Provider{
		{Key: "zen", Name: "OpenCode Zen", Short: "Zen", Kind: modelsetup.Hosted,
			BaseURL: url + "/zen/v1", MessagesURL: url + "/zen", KeyEnv: "TEST_ZEN_KEY",
			CatalogID: "opencode", EffortField: llm.EffortFieldReasoningEffort, Headers: headers},
		{Key: "go", Name: "OpenCode Go", Short: "Go", Kind: modelsetup.Hosted,
			BaseURL: url + "/go/v1", MessagesURL: url + "/go", KeyEnv: "TEST_GO_KEY",
			CatalogID: "opencode-go", EffortField: llm.EffortFieldReasoningEffort, Headers: headers},
		{Key: "local", Name: "Local server", Short: "local", Kind: modelsetup.Local, BaseURL: "http://localhost:8080/v1"},
		{Key: "other", Name: "Other endpoint", Kind: modelsetup.Other},
	}
	modelsetup.CatalogURL = url + "/models-dev.json"
	t.Setenv("TEST_GO_KEY", "")
	t.Setenv("TEST_ZEN_KEY", "")
}

func (p *providerStub) provider(key string) modelsetup.Provider {
	for _, q := range modelsetup.Providers {
		if q.Key == key {
			return q
		}
	}
	p.t.Fatalf("no provider %q", key)
	return modelsetup.Provider{}
}

// seed fetches the catalog and both lists into the cache as of now.
func (p *providerStub) seed(t *testing.T, now time.Time) {
	t.Helper()
	dir := cacheDir(t)
	if _, _, err := modelsetup.LoadCatalog(context.Background(), nil, dir, now); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"go", "zen"} {
		if _, err := modelsetup.RefreshList(context.Background(), nil, dir, p.provider(key), "", nil, now); err != nil {
			t.Fatal(err)
		}
	}
	p.mu.Lock()
	p.gets = map[string]int{}
	p.mu.Unlock()
}

func (p *providerStub) getCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, c := range p.gets {
		n += c
	}
	return n
}

func (p *providerStub) postsFor(model string) []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []map[string]any
	for _, b := range p.posts {
		if b["model"] == model {
			out = append(out, b)
		}
	}
	return out
}

func cacheDir(t *testing.T) string {
	t.Helper()
	dir, err := modelsetup.CacheDir()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// offerFixture is an ACP fixture whose config has three rows, one of them
// kimi-k3 on the stand-in OpenCode Go, and the stand-in providers installed.
func offerFixture(t *testing.T) (*acpFixture, *providerStub) {
	t.Helper()
	f := newACPFixture(t, "")
	stub := newProviderStub(t)
	stub.install(t)
	body := fmt.Sprintf(`llm:
  base_url: %[1]s
  model: fast-model
  api_key: none
  api_backend: chat_completions
models:
  - id: fast
    name: Fast
    model: fast-model
    base_url: %[1]s
  - id: deep
    name: Deep
    model: deep-model
    base_url: %[1]s
    efforts:
      - value: low
      - value: high
        default: true
  - id: kimi
    name: Kimi
    model: kimi-k3
    base_url: %[2]s/go/v1
    api_key_env: TEST_GO_KEY
workspace:
  root: "."
`+acpTestTools, f.endpoint.server.URL, stub.server.URL)
	if err := os.WriteFile(f.config, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return f, stub
}

// modelOption is the model setting among the configOptions of an answer.
func modelOption(t *testing.T, result map[string]any) map[string]any {
	t.Helper()
	for _, o := range result["configOptions"].([]any) {
		if opt := o.(map[string]any); opt["id"] == "model" {
			return opt
		}
	}
	t.Fatalf("no model setting in %v", result)
	return nil
}

func effortOption(result map[string]any) map[string]any {
	for _, o := range result["configOptions"].([]any) {
		if opt := o.(map[string]any); opt["id"] == "effort" {
			return opt
		}
	}
	return nil
}

// groupsOf gives the model setting's groups by id, and their ids in order;
// nil when the setting is not in groups.
func groupsOf(opt map[string]any) (map[string]map[string]any, []string) {
	list := opt["options"].([]any)
	if len(list) == 0 {
		return nil, nil
	}
	if _, grouped := list[0].(map[string]any)["group"]; !grouped {
		return nil, nil
	}
	byID := map[string]map[string]any{}
	var order []string
	for _, g := range list {
		group := g.(map[string]any)
		byID[group["group"].(string)] = group
		order = append(order, group["group"].(string))
	}
	return byID, order
}

// choices is the values of a list of choices, and each choice by value.
func choices(list any) ([]string, map[string]map[string]any) {
	var values []string
	byValue := map[string]map[string]any{}
	for _, c := range list.([]any) {
		choice := c.(map[string]any)
		values = append(values, choice["value"].(string))
		byValue[choice["value"].(string)] = choice
	}
	return values, byValue
}

// effortsOf is a choice's _meta: its effort values and its default effort.
func effortsOf(choice map[string]any) ([]string, string) {
	meta, ok := choice["_meta"].(map[string]any)
	if !ok {
		return nil, ""
	}
	var values []string
	for _, e := range meta["efforts"].([]any) {
		values = append(values, e.(map[string]any)["value"].(string))
	}
	def, _ := meta["defaultEffort"].(string)
	return values, def
}

func withoutKey(opt map[string]any) []map[string]any {
	meta, _ := opt["_meta"].(map[string]any)
	list, _ := meta["providersWithoutKey"].([]any)
	var out []map[string]any
	for _, p := range list {
		out = append(out, p.(map[string]any))
	}
	return out
}

func savedRow(t *testing.T, id string) (config.ModelEntry, bool) {
	t.Helper()
	rows, err := config.ReadSavedModels()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.ID == id {
			return r, true
		}
	}
	return config.ModelEntry{}, false
}

// TestACPModelSettingOffersEachProvidersModels: with a key for OpenCode Go
// only, the model setting is the rows and then a group of the chat models Go
// serves that no row has, every choice with its effort levels, and the
// setting names OpenCode Zen as having no key. With no key at all it is the
// rows alone, not in groups.
func TestACPModelSettingOffersEachProvidersModels(t *testing.T) {
	f, stub := offerFixture(t)
	stub.seed(t, time.Now())
	t.Setenv("TEST_GO_KEY", "go-key")

	c := startACP(t, f.config)
	c.call("initialize", map[string]any{"protocolVersion": 1})
	created := c.call("session/new", map[string]any{"cwd": f.workspace, "mcpServers": []any{}})
	opt := modelOption(t, created)
	if opt["currentValue"] != "fast" {
		t.Errorf("current model %v, want fast", opt["currentValue"])
	}
	groups, order := groupsOf(opt)
	if !reflect.DeepEqual(order, []string{"rows", "go"}) {
		t.Fatalf("groups %v, want rows and go", order)
	}
	if groups["go"]["name"] != "OpenCode Go" {
		t.Errorf("the go group is named %v", groups["go"]["name"])
	}

	rows, rowsByValue := choices(groups["rows"]["options"])
	if !reflect.DeepEqual(rows, []string{"fast", "deep", "kimi"}) {
		t.Errorf("rows %v", rows)
	}
	if efforts, def := effortsOf(rowsByValue["deep"]); !reflect.DeepEqual(efforts, []string{"low", "high"}) || def != "high" {
		t.Errorf("deep's efforts %v starting at %q, want low and high starting at high", efforts, def)
	}
	if _, has := rowsByValue["fast"]["_meta"]; has {
		t.Errorf("fast, which has no effort levels, has a _meta: %v", rowsByValue["fast"])
	}

	// kimi-k3 is a row already; bge-m3 is an embedding model and
	// whisper-large-v3 a transcription one; gemini-4 is served over Google's
	// protocol; old-model is deprecated on models.dev.
	offered, byValue := choices(groups["go"]["options"])
	want := []string{"broken-model-go", "deepseek-v4.1-flash-go", "glm-5.3-go", "minimax-m3-go", "mystery-model-go"}
	if !reflect.DeepEqual(offered, want) {
		t.Errorf("offered %v, want %v", offered, want)
	}
	if name := byValue["deepseek-v4.1-flash-go"]["name"]; name != "DeepSeek V4.1 Flash (Go)" {
		t.Errorf("name %v, want DeepSeek V4.1 Flash (Go)", name)
	}
	if efforts, def := effortsOf(byValue["glm-5.3-go"]); !reflect.DeepEqual(efforts, []string{"low", "high", "max"}) || def != "high" {
		t.Errorf("glm-5.3-go's efforts %v starting at %q", efforts, def)
	}
	glmMeta := byValue["glm-5.3-go"]["_meta"].(map[string]any)
	if first := glmMeta["efforts"].([]any)[0].(map[string]any); first["name"] != "low" {
		t.Errorf("an effort level reads %v", first)
	}
	if _, has := byValue["minimax-m3-go"]["_meta"]; has {
		t.Errorf("minimax-m3-go, which has no effort levels, has a _meta")
	}

	if got := withoutKey(opt); len(got) != 1 || got[0]["name"] != "OpenCode Zen" || got[0]["key"] != "zen" || got[0]["keyEnv"] != "TEST_ZEN_KEY" {
		t.Errorf("providersWithoutKey %v, want OpenCode Zen, key zen, with TEST_ZEN_KEY", got)
	}

	t.Setenv("TEST_GO_KEY", "")
	created = c.call("session/new", map[string]any{"cwd": f.workspace, "mcpServers": []any{}})
	opt = modelOption(t, created)
	if groups, _ := groupsOf(opt); groups != nil {
		t.Fatalf("with no key the setting is in groups: %v", opt["options"])
	}
	if values, _ := choices(opt["options"]); !reflect.DeepEqual(values, []string{"fast", "deep", "kimi"}) {
		t.Errorf("with no key the choices are %v, want the rows", values)
	}
	if got := withoutKey(opt); len(got) != 2 {
		t.Errorf("providersWithoutKey %v, want both providers", got)
	}

	c.stop()
	if n := stub.getCount(); n != 0 {
		t.Errorf("the providers were asked %d times, with every copy fresh", n)
	}
}

// TestACPChoosingAnOfferedModelAddsItsRow: choosing an offered model saves
// its row to models.yaml and puts the session on it; a model models.dev does
// not describe is sent a test request first, and one that fails it is not
// added.
func TestACPChoosingAnOfferedModelAddsItsRow(t *testing.T) {
	f, stub := offerFixture(t)
	stub.seed(t, time.Now())
	t.Setenv("TEST_GO_KEY", "go-key")

	c := startACP(t, f.config)
	c.call("initialize", map[string]any{"protocolVersion": 1})
	id := c.call("session/new", map[string]any{"cwd": f.workspace, "mcpServers": []any{}})["sessionId"].(string)

	changed := c.call("session/set_config_option", map[string]any{"sessionId": id, "configId": "model", "value": "glm-5.3-go"})
	opt := modelOption(t, changed)
	if opt["currentValue"] != "glm-5.3-go" {
		t.Errorf("current model %v, want glm-5.3-go", opt["currentValue"])
	}
	groups, _ := groupsOf(opt)
	rows, _ := choices(groups["rows"]["options"])
	offered, _ := choices(groups["go"]["options"])
	if !reflect.DeepEqual(rows, []string{"fast", "deep", "kimi", "glm-5.3-go"}) {
		t.Errorf("rows %v, want glm-5.3-go added after the others", rows)
	}
	for _, v := range offered {
		if v == "glm-5.3-go" {
			t.Errorf("glm-5.3-go is still offered as well")
		}
	}
	if effort := effortOption(changed); effort == nil || effort["currentValue"] != "high" {
		t.Errorf("effort setting %v, want one on high", effort)
	}
	row, ok := savedRow(t, "glm-5.3-go")
	if !ok {
		t.Fatal("glm-5.3-go is not in models.yaml")
	}
	if row.Model != "glm-5.3" || row.BaseURL != stub.server.URL+"/go/v1" || row.APIKeyEnv != "TEST_GO_KEY" || row.Name != "GLM-5.3 (Go)" {
		t.Errorf("saved row %+v", row)
	}
	if posts := stub.postsFor("glm-5.3"); len(posts) != 0 {
		t.Errorf("a model models.dev describes was sent a test request")
	}

	c.call("session/prompt", textPrompt(id, "Hello?"))
	posts := stub.postsFor("glm-5.3")
	if len(posts) != 1 || posts[0]["_path"] != "/go/v1/chat/completions" || posts[0]["reasoning_effort"] != "high" {
		t.Errorf("the prompt's requests to the provider: %v", posts)
	}

	// mystery-model is not on models.dev: a test request finds it answers.
	c.call("session/set_config_option", map[string]any{"sessionId": id, "configId": "model", "value": "mystery-model-go"})
	if len(stub.postsFor("mystery-model")) != 1 {
		t.Errorf("mystery-model was sent %d requests, want one test request", len(stub.postsFor("mystery-model")))
	}
	if row, ok := savedRow(t, "mystery-model-go"); !ok || row.APIBackend != llm.BackendChatCompletions {
		t.Errorf("mystery-model-go saved %v as %+v", ok, row)
	}

	// broken-model is refused over every protocol, so it is not added.
	_, rpcErr := c.wait(c.start("session/set_config_option", map[string]any{"sessionId": id, "configId": "model", "value": "broken-model-go"}))
	if rpcErr == nil || !strings.Contains(fmt.Sprint(rpcErr["message"]), "did not answer a test request") {
		t.Errorf("choosing broken-model-go answered %v, want the test request's failure", rpcErr)
	}
	if _, ok := savedRow(t, "broken-model-go"); ok {
		t.Error("broken-model-go was saved after failing its test request")
	}
	if _, rpcErr := c.wait(c.start("session/set_config_option", map[string]any{"sessionId": id, "configId": "model", "value": "none-such-go"})); rpcErr == nil {
		t.Error("choosing a model nobody offers succeeded")
	}
}

// TestACPSessionNewDoesNotWaitForTheProviders: with nothing in the cache,
// session/new answers with the rows while the providers have not answered,
// and the lists it fetched in the background are there for the next process.
// With copies a day old, it answers from them and fetches them again.
func TestACPSessionNewDoesNotWaitForTheProviders(t *testing.T) {
	f, stub := offerFixture(t)
	t.Setenv("TEST_GO_KEY", "go-key")
	hold := make(chan struct{})
	stub.mu.Lock()
	stub.hold = hold
	stub.mu.Unlock()

	first := startACP(t, f.config)
	first.call("initialize", map[string]any{"protocolVersion": 1})
	opt := modelOption(t, first.call("session/new", map[string]any{"cwd": f.workspace, "mcpServers": []any{}}))
	if groups, _ := groupsOf(opt); groups != nil {
		t.Errorf("with nothing cached the setting offers %v", opt["options"])
	}
	deadline := time.Now().Add(10 * time.Second)
	for stub.getCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	stub.mu.Lock()
	asked := map[string]int{}
	for k, v := range stub.gets {
		asked[k] = v
	}
	auth := stub.auth["/go/v1/models"]
	stub.mu.Unlock()
	if asked["/go/v1/models"] != 1 || asked["/models-dev.json"] != 1 || asked["/zen/v1/models"] != 0 {
		t.Errorf("fetched in the background: %v, want Go's list and the catalog", asked)
	}
	if auth != "Bearer go-key" {
		t.Errorf("Go's list was asked for with %q", auth)
	}
	close(hold)
	first.stop()

	if list, fresh := modelsetup.CachedList(cacheDir(t), stub.provider("go"), time.Now()); !fresh || len(list) != len(stubLists["go"]) {
		t.Fatalf("Go's list was not kept: %d models, fresh %v", len(list), fresh)
	}
	second := startACP(t, f.config)
	second.call("initialize", map[string]any{"protocolVersion": 1})
	opt = modelOption(t, second.call("session/new", map[string]any{"cwd": f.workspace, "mcpServers": []any{}}))
	groups, _ := groupsOf(opt)
	if offered, _ := choices(groups["go"]["options"]); len(offered) != 5 {
		t.Errorf("the next process offers %v", offered)
	}
	second.stop()

	// A day later, with Go's list as it was then holding one other model.
	dir := cacheDir(t)
	then := time.Now().Add(-48 * time.Hour)
	if err := modelsetup.SaveList(dir, stub.provider("go"), []modelsetup.ListedModel{{ID: "retired-model"}}, then); err != nil {
		t.Fatal(err)
	}
	hold = make(chan struct{})
	stub.mu.Lock()
	stub.hold, stub.gets = hold, map[string]int{}
	stub.mu.Unlock()
	third := startACP(t, f.config)
	third.call("initialize", map[string]any{"protocolVersion": 1})
	opt = modelOption(t, third.call("session/new", map[string]any{"cwd": f.workspace, "mcpServers": []any{}}))
	groups, _ = groupsOf(opt)
	if offered, _ := choices(groups["go"]["options"]); !reflect.DeepEqual(offered, []string{"retired-model-go"}) {
		t.Errorf("from the day-old copy the setting offers %v", offered)
	}
	close(hold)
	third.stop()
	if list, fresh := modelsetup.CachedList(dir, stub.provider("go"), time.Now()); !fresh || len(list) != len(stubLists["go"]) {
		t.Errorf("the day-old list was not fetched again: %d models, fresh %v", len(list), fresh)
	}
}

// TestACPSessionNewLeavesNothingOnDisk: a session made and never prompted
// writes no directory, is not listed and cannot be loaded; its first prompt
// writes it. initialize says so.
func TestACPSessionNewLeavesNothingOnDisk(t *testing.T) {
	f := newACPFixture(t, "")
	scratch := t.TempDir()
	c := startACP(t, f.config)
	init := c.call("initialize", map[string]any{"protocolVersion": 1})
	if meta, _ := init["_meta"].(map[string]any); meta["sessionsWrittenAtFirstPrompt"] != true {
		t.Errorf("initialize's _meta is %v, want sessionsWrittenAtFirstPrompt", init["_meta"])
	}
	id := c.call("session/new", map[string]any{"cwd": scratch, "mcpServers": []any{}})["sessionId"].(string)
	c.call("session/set_config_option", map[string]any{"sessionId": id, "configId": "model", "value": "default"})

	sessions := filepath.Join(f.home, ".kvit-coder", "sessions")
	if _, err := os.Stat(filepath.Join(sessions, id)); err == nil {
		t.Errorf("session/new wrote %s", filepath.Join(sessions, id))
	}
	if listed := c.call("session/list", map[string]any{})["sessions"].([]any); len(listed) != 0 {
		t.Errorf("session/list gives %v", listed)
	}
	other := startACP(t, f.config)
	other.call("initialize", map[string]any{"protocolVersion": 1})
	if _, rpcErr := other.wait(other.start("session/load", map[string]any{"sessionId": id, "cwd": scratch, "mcpServers": []any{}})); rpcErr == nil {
		t.Error("loading a session that was never written succeeded")
	}
	if _, rpcErr := c.wait(c.start("_session/async_task/stop", map[string]any{"sessionId": id, "asyncTaskId": "1"})); rpcErr == nil {
		t.Error("stopping a task of a session that has run nothing succeeded")
	}
	if _, err := os.Stat(filepath.Join(sessions, id)); err == nil {
		t.Errorf("asking to stop a task wrote the session")
	}

	f.endpoint.script(textReply("Hello."))
	c.call("session/prompt", textPrompt(id, "Hello?"))
	listed := c.call("session/list", map[string]any{"cwd": scratch})["sessions"].([]any)
	if len(listed) != 1 || listed[0].(map[string]any)["sessionId"] != id {
		t.Errorf("after a prompt session/list gives %v", listed)
	}
}

// TestModelFlagAddsAnOfferedModel: -m with an offered id adds its row and
// runs the turn on it, with the effort given after a colon; `auth` with the
// same id finds the provider and key without adding anything.
func TestModelFlagAddsAnOfferedModel(t *testing.T) {
	f, stub := offerFixture(t)
	stub.seed(t, time.Now())
	t.Setenv("TEST_GO_KEY", "go-key")

	target, err := authTarget(authFlags{configPath: f.config, model: "mystery-model-go"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if target.BaseURL != stub.server.URL+"/go/v1" || target.Model != "mystery-model" || target.KeyEnv != "TEST_GO_KEY" || target.Key != "go-key" {
		t.Errorf("auth target %+v", target)
	}
	if _, ok := savedRow(t, "mystery-model-go"); ok || len(stub.postsFor("mystery-model")) != 0 {
		t.Error("auth added the model or tested it")
	}

	writer := ui.NewWriter(0)
	writer.SetHeadless(true)
	writer.SetStdout(io.Discard)
	writer.SetStderr(io.Discard)
	turn, err := prepareTurn(turnOptions{
		Parent:      context.Background(),
		Writer:      writer,
		ConfigPath:  f.config,
		ConfigName:  config.DefaultConfigName,
		ModelRef:    "deepseek-v4.1-flash-go:max",
		SessionName: "model-flag",
		Workspace:   f.workspace,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer turn.Close()
	llmCfg := turn.cfg.LLM
	if llmCfg.Model != "deepseek-v4.1-flash" || llmCfg.BaseURL != stub.server.URL+"/go/v1" || llmCfg.ReasoningEffort != "max" {
		t.Errorf("the turn runs on %s at %s with effort %q", llmCfg.Model, llmCfg.BaseURL, llmCfg.ReasoningEffort)
	}
	if _, ok := savedRow(t, "deepseek-v4.1-flash-go"); !ok {
		t.Error("-m did not save the row")
	}
}
