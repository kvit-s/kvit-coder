package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kvit-s/kvit-coder/internal/config"
	"github.com/kvit-s/kvit-coder/internal/modelsetup"
)

// These tests are about `kvit-coder models`, with the stand-in providers of
// acp_models_test.go in place of OpenCode and models.dev.

// modelsRun runs the command in this process, so that it sees the stand-ins.
func modelsRun(args ...string) (code int, stdout, stderr string) {
	var out, errs bytes.Buffer
	code = runModels(args, &out, &errs)
	return code, out.String(), errs.String()
}

// modelsJSON runs `kvit-coder models --json` and returns its providers by
// key, read without the program's own types so that the field names other
// programs depend on are what is checked.
func modelsJSON(t *testing.T, args ...string) map[string]map[string]any {
	t.Helper()
	code, stdout, stderr := modelsRun(append([]string{"--json"}, args...)...)
	if code != 0 {
		t.Fatalf("exit %d, want 0; stderr: %s", code, stderr)
	}
	var doc struct {
		Providers []map[string]any `json:"providers"`
	}
	dec := json.NewDecoder(strings.NewReader(stdout))
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("stdout is not a JSON object: %v: %q", err, stdout)
	}
	if dec.More() {
		t.Errorf("stdout has more than one JSON value: %q", stdout)
	}
	byKey := map[string]map[string]any{}
	var order []string
	for _, p := range doc.Providers {
		byKey[p["key"].(string)] = p
		order = append(order, p["key"].(string))
	}
	if !reflect.DeepEqual(order, []string{"zen", "go"}) {
		t.Fatalf("providers %v, want zen and go", order)
	}
	return byKey
}

// modelsOf is a provider's model ids in order, and each model by its id.
func modelsOf(provider map[string]any, field string) ([]string, map[string]map[string]any) {
	var order []string
	byModel := map[string]map[string]any{}
	list, _ := provider[field].([]any)
	for _, v := range list {
		m := v.(map[string]any)
		order = append(order, m["model"].(string))
		byModel[m["model"].(string)] = m
	}
	return order, byModel
}

func checkNoSessions(t *testing.T, home string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(home, ".kvit-coder", "sessions")); !os.IsNotExist(err) {
		t.Errorf("the command made a sessions directory (%v)", err)
	}
}

// TestModelsListsProvidersWithAndWithoutAKey: with a fresh cache and a key for
// OpenCode Go only, both providers' models are listed with no request sent and
// no session made, and the ids are those `kvit-coder acp` and -m take.
func TestModelsListsProvidersWithAndWithoutAKey(t *testing.T) {
	f, stub := offerFixture(t)
	stub.seed(t, time.Now())
	t.Setenv("TEST_GO_KEY", "go-key")

	got := modelsJSON(t, "-config", f.config)
	goP, zen := got["go"], got["zen"]
	if goP["name"] != "OpenCode Go" || goP["keyEnv"] != "TEST_GO_KEY" || goP["hasKey"] != true {
		t.Errorf("OpenCode Go reads %v", goP)
	}
	if zen["name"] != "OpenCode Zen" || zen["keyEnv"] != "TEST_ZEN_KEY" || zen["hasKey"] != false {
		t.Errorf("OpenCode Zen reads %v", zen)
	}
	for key, p := range got {
		if e, has := p["error"]; has {
			t.Errorf("%s has an error: %v", key, e)
		}
	}

	zenOrder, zenModels := modelsOf(zen, "models")
	if !reflect.DeepEqual(zenOrder, []string{"big-pickle"}) {
		t.Fatalf("OpenCode Zen's models %v", zenOrder)
	}
	want := map[string]any{
		"id": "big-pickle-zen", "model": "big-pickle", "name": "Big Pickle (Zen)", "row": false,
		"efforts": []any{
			map[string]any{"value": "low", "name": "low"},
			map[string]any{"value": "medium", "name": "medium"},
			map[string]any{"value": "high", "name": "high"},
		},
		"defaultEffort": "high",
	}
	if !reflect.DeepEqual(zenModels["big-pickle"], want) {
		t.Errorf("big-pickle reads %v, want %v", zenModels["big-pickle"], want)
	}

	// bge-m3 is an embedding model and whisper-large-v3 a transcription one.
	// kimi-k3 is a row, under its own id.
	order, models := modelsOf(goP, "models")
	if want := []string{"broken-model", "deepseek-v4.1-flash", "glm-5.3", "kimi-k3", "minimax-m3", "mystery-model"}; !reflect.DeepEqual(order, want) {
		t.Errorf("OpenCode Go's models %v, want %v", order, want)
	}
	if kimi := models["kimi-k3"]; kimi["id"] != "kimi" || kimi["name"] != "Kimi" || kimi["row"] != true {
		t.Errorf("kimi-k3, which is a row, reads %v", kimi)
	}
	if _, has := models["minimax-m3"]["efforts"]; has {
		t.Errorf("minimax-m3, which has no effort levels, reads %v", models["minimax-m3"])
	}
	order, unusable := modelsOf(goP, "unusable")
	if !reflect.DeepEqual(order, []string{"gemini-4", "old-model"}) {
		t.Errorf("not usable %v, want gemini-4 and old-model", order)
	}
	if r := unusable["gemini-4"]["reason"].(string); !strings.Contains(r, "Gemini protocol") {
		t.Errorf("gemini-4 is not usable because it %q", r)
	}
	if r := unusable["old-model"]["reason"].(string); !strings.Contains(r, "deprecated") {
		t.Errorf("old-model is not usable because it is %q", r)
	}

	// Signed in to both, every model that is not a row is an offer by its id.
	t.Setenv("TEST_ZEN_KEY", "zen-key")
	cfg, err := config.Load(f.config)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range got {
		_, models := modelsOf(p, "models")
		for model, m := range models {
			if m["row"] == true {
				continue
			}
			if o, ok := findOffer(context.Background(), cfg, m["id"].(string), io.Discard); !ok || o.Row.Model != model {
				t.Errorf("%v is offered as %+v (%v), want %s", m["id"], o.Row, ok, model)
			}
		}
	}

	if n := stub.getCount(); n != 0 {
		t.Errorf("the providers were asked %d times, with every copy fresh", n)
	}
	checkNoSessions(t, f.home)
}

// TestModelsForAPerson: without --json the same models are lines of text, a
// star on the rows, with how to sign in to a provider that has no key.
func TestModelsForAPerson(t *testing.T) {
	f, stub := offerFixture(t)
	stub.seed(t, time.Now())
	t.Setenv("TEST_GO_KEY", "go-key")
	code, out, stderr := modelsRun("-config", f.config)
	if code != 0 || stderr != "" {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	for _, want := range []string{
		"OpenCode Zen: 1 model, no key; sign in with: kvit-coder auth login --provider zen\n",
		"OpenCode Go: 6 models, has a key\n",
		"\n  big-pickle-zen  Big Pickle (Zen)",
		"\n* kimi ",
		"\n  glm-5.3-go ",
		"Not usable (deprecated on models.dev): old-model\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the list does not have %q:\n%s", want, out)
		}
	}
}

// TestModelsFetchesWhatIsMissingOrAskedFor: with nothing cached the lists and
// the catalog are fetched, a provider without a key asked without one; the
// next run uses the copies; --refresh fetches them all again. A list fetched
// without a key is not one `kvit-coder acp` reads after somebody signs in.
func TestModelsFetchesWhatIsMissingOrAskedFor(t *testing.T) {
	f, stub := offerFixture(t)
	t.Setenv("TEST_GO_KEY", "go-key")
	asked := func() map[string]int {
		stub.mu.Lock()
		defer stub.mu.Unlock()
		gets := stub.gets
		stub.gets = map[string]int{}
		return gets
	}
	all := map[string]int{"/models-dev.json": 1, "/go/v1/models": 1, "/zen/v1/models": 1}

	first := modelsJSON(t, "-config", f.config)
	if got := asked(); !reflect.DeepEqual(got, all) {
		t.Errorf("with nothing cached it fetched %v, want %v", got, all)
	}
	if order, _ := modelsOf(first["zen"], "models"); !reflect.DeepEqual(order, []string{"big-pickle"}) {
		t.Errorf("OpenCode Zen's models %v", order)
	}
	stub.mu.Lock()
	goAuth, zenAuth := stub.auth["/go/v1/models"], stub.auth["/zen/v1/models"]
	stub.mu.Unlock()
	if goAuth != "Bearer go-key" || zenAuth != "" {
		t.Errorf("the lists were asked for with %q and %q", goAuth, zenAuth)
	}

	if again := modelsJSON(t, "-config", f.config); !reflect.DeepEqual(again, first) {
		t.Errorf("the second run gives %v, want %v", again, first)
	}
	if got := asked(); len(got) != 0 {
		t.Errorf("the second run fetched %v", got)
	}

	// Copies that are fresh and wrong, to see --refresh replace them.
	if err := modelsetup.SaveList(cacheDir(t), stub.provider("go"), []modelsetup.ListedModel{{ID: "retired-model"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := modelsJSON(t, "--refresh", "-config", f.config); !reflect.DeepEqual(got, first) {
		t.Errorf("--refresh gives %v, want %v", got, first)
	}
	if got := asked(); !reflect.DeepEqual(got, all) {
		t.Errorf("--refresh fetched %v, want %v", got, all)
	}

	t.Setenv("TEST_ZEN_KEY", "zen-key")
	src := readOfferSources(time.Now())
	if len(src.lists["zen"]) != 0 || len(src.staleLists) != 1 || src.staleLists[0].Key != "zen" {
		t.Errorf("signed in, acp reads the list fetched without a key: %v, to fetch %v", src.lists["zen"], src.staleLists)
	}
	checkNoSessions(t, f.home)
}

// TestModelsWhenTheProvidersDoNotAnswer: a provider that cannot be asked is
// listed from its older copy, or from models.dev, and says so in its error;
// with neither for any provider the command fails.
func TestModelsWhenTheProvidersDoNotAnswer(t *testing.T) {
	f, stub := offerFixture(t)
	dir := cacheDir(t)
	if _, _, err := modelsetup.LoadCatalog(context.Background(), nil, dir, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := modelsetup.SaveList(dir, stub.provider("zen"), []modelsetup.ListedModel{{ID: "older-model"}}, time.Now().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	stub.server.Close()

	got := modelsJSON(t, "-config", f.config)
	if order, _ := modelsOf(got["zen"], "models"); !reflect.DeepEqual(order, []string{"older-model"}) {
		t.Errorf("OpenCode Zen's models %v, want its older copy", order)
	}
	// models.dev's entry for OpenCode Go, without its deprecated model.
	if order, _ := modelsOf(got["go"], "models"); !reflect.DeepEqual(order, []string{"deepseek-v4.1-flash", "glm-5.3", "kimi-k3", "minimax-m3"}) {
		t.Errorf("OpenCode Go's models %v, want those of models.dev", order)
	}
	for key, p := range got {
		if e, _ := p["error"].(string); e == "" {
			t.Errorf("%s does not say it could not be asked", key)
		}
	}

	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := modelsRun("--json", "-config", f.config)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "OpenCode Go did not list its models") || !strings.Contains(stderr, "no provider's models could be fetched") {
		t.Errorf("with nothing to list: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	checkNoSessions(t, f.home)
}

// TestModelsWithoutAConfiguration: on a new install the command lists the
// models all the same, and marks the rows saved in models.yaml.
func TestModelsWithoutAConfiguration(t *testing.T) {
	f, stub := offerFixture(t)
	stub.seed(t, time.Now())
	t.Chdir(f.workspace)
	if _, err := config.AppendSavedModelOnce(config.ModelEntry{ID: "pickle", Model: "big-pickle", BaseURL: stub.server.URL + "/zen/v1"}); err != nil {
		t.Fatal(err)
	}
	_, models := modelsOf(modelsJSON(t)["zen"], "models")
	if m := models["big-pickle"]; m["id"] != "pickle" || m["row"] != true {
		t.Errorf("big-pickle, which is saved as pickle, reads %v", m)
	}
}

// TestModelsExitStatus runs the program itself: 2 for a command it does not
// understand, 1 for a configuration it cannot read, nothing on standard
// output for either.
func TestModelsExitStatus(t *testing.T) {
	home := t.TempDir()
	for _, c := range []struct {
		args   []string
		code   int
		stderr string
	}{
		{[]string{"--no-such-flag"}, 2, "no-such-flag"},
		{[]string{"zen"}, 2, `unexpected argument "zen"`},
		{[]string{"-config", filepath.Join(home, "none.yaml")}, 1, "none.yaml"},
		{[]string{"--help"}, 0, "Usage: kvit-coder models"},
	} {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^$", "--", "models"}, c.args...)...)
		cmd.Dir = home
		cmd.Env = append(os.Environ(), "KVIT_CODER_RUN_MAIN=1", "HOME="+home, "USERPROFILE="+home, "KVIT_CODER_CONFIG=")
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		_ = cmd.Run()
		if code := cmd.ProcessState.ExitCode(); code != c.code || stdout.Len() != 0 || !strings.Contains(stderr.String(), c.stderr) {
			t.Errorf("models %v: exit %d, stdout %q, stderr %q; want exit %d and %q", c.args, code, stdout.String(), stderr.String(), c.code, c.stderr)
		}
	}
	checkNoSessions(t, home)
}
