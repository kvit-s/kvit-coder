package modelsetup

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// listTimeout bounds one GET /models. A local server answers in
// milliseconds, a hosted gateway in well under a second.
const listTimeout = 20 * time.Second

// ListedModel is one model an endpoint says it serves.
type ListedModel struct {
	ID string `json:"id"`
	// Context is the context size the endpoint reports, or 0: vLLM puts
	// max_model_len in its model list, and for llama.cpp ServerContext asks
	// /props. Hosted gateways report nothing here; models.dev has it.
	Context int `json:"context,omitempty"`
	// Kind and Outputs are what the endpoint says the model is for, when it
	// says. OpenCode gives each model a type ("chat", "embedding", "image",
	// "video" and others) and the kinds of output it produces ("text",
	// "embedding", "image/png"). llama.cpp, vLLM, Ollama and LM Studio give
	// neither, so both are empty for a local server.
	Kind    string   `json:"kind,omitempty"`
	Outputs []string `json:"outputs,omitempty"`
}

// otherKinds are the kinds of model an endpoint can name that no agent turn
// can run on. The outputs do not tell all of them apart: OpenCode's
// transcription models produce text alone, and some of its image, video and
// live-audio ("realtime") models produce text beside their pictures or sound.
var otherKinds = map[string]bool{
	"embedding":     true,
	"embeddings":    true,
	"transcription": true,
	"speech":        true,
	"realtime":      true,
	"image":         true,
	"video":         true,
	"decision":      true,
}

// Chats reports whether the model can hold the conversation an agent turn
// is. When the endpoint describes the model, it cannot if it is of a kind in
// otherKinds or produces no text. A kind not listed there counts as chat,
// because endpoints other than OpenCode have their own words for one. When the
// endpoint does not describe it, an id with "embed" in it marks an embedding
// model, as in Ollama's nomic-embed-text.
func (m ListedModel) Chats() bool {
	if m.Kind == "" && len(m.Outputs) == 0 {
		return !strings.Contains(strings.ToLower(m.ID), "embed")
	}
	if otherKinds[strings.ToLower(m.Kind)] {
		return false
	}
	if len(m.Outputs) == 0 {
		return true
	}
	for _, o := range m.Outputs {
		if o == "text" {
			return true
		}
	}
	return false
}

// ListModels asks an OpenAI-compatible endpoint which models it serves:
// GET <baseURL>/models, the request llama.cpp, vLLM, Ollama, LM Studio and
// the hosted gateways all answer. The list is sorted by id.
func ListModels(ctx context.Context, client *http.Client, baseURL, key string, headers map[string]string) ([]ListedModel, error) {
	if client == nil {
		client = http.DefaultClient
	}
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	url := strings.TrimRight(baseURL, "/") + "/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %d: %s", url, resp.StatusCode, shorten(string(body), 300))
	}
	var list struct {
		Data []struct {
			ID          string `json:"id"`
			MaxModelLen int    `json:"max_model_len"`
			// Read one by one in listedKind, so an endpoint that shapes them
			// differently still has its list read.
			Type       json.RawMessage `json:"type"`
			Modalities json.RawMessage `json:"modalities"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("%s did not answer with a model list: %w", url, err)
	}
	var models []ListedModel
	seen := map[string]bool{}
	for _, m := range list.Data {
		if m.ID == "" || seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		kind, outputs := listedKind(m.Type, m.Modalities)
		models = append(models, ListedModel{ID: m.ID, Context: m.MaxModelLen, Kind: kind, Outputs: outputs})
	}
	sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
	return models, nil
}

// listedKind reads a model list entry's "type" string and the "output" list
// of its "modalities" object, OpenCode's shape. Anything else reads as not
// given.
func listedKind(typ, modalities json.RawMessage) (string, []string) {
	var kind string
	if len(typ) > 0 {
		_ = json.Unmarshal(typ, &kind)
	}
	var mods struct {
		Output []string `json:"output"`
	}
	if len(modalities) > 0 && json.Unmarshal(modalities, &mods) != nil {
		mods.Output = nil
	}
	return kind, mods.Output
}

// ServerContext asks a llama.cpp server for the context size it was started
// with, from GET /props at the address without its /v1. Any other server, or
// any failure, gives 0, and the row is written without a context size.
func ServerContext(ctx context.Context, client *http.Client, baseURL string) int {
	if client == nil {
		client = http.DefaultClient
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	url := strings.TrimSuffix(strings.TrimRight(baseURL, "/"), "/v1") + "/props"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0
	}
	var props struct {
		Settings struct {
			NCtx int `json:"n_ctx"`
		} `json:"default_generation_settings"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&props); err != nil {
		return 0
	}
	return props.Settings.NCtx
}

// shorten cuts s to n bytes for an error message, on a rune boundary.
func shorten(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}
