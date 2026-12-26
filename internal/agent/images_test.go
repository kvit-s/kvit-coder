package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kvit-s/kvit-coder/internal/llm"
	"github.com/kvit-s/kvit-coder/internal/tools"
)

// stubImageTool returns a fixed image attachment like ReadImage would.
type stubImageTool struct {
	part llm.ImagePart
}

type stubImageResult struct {
	Summary string          `json:"summary"`
	images  []llm.ImagePart `json:"-"`
}

func (r *stubImageResult) ToolImages() []llm.ImagePart { return r.images }

func (s *stubImageTool) Name() string        { return "ReadImage" }
func (s *stubImageTool) Description() string { return "test image tool" }
func (s *stubImageTool) JSONSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}
func (s *stubImageTool) Check(ctx context.Context, args json.RawMessage) error { return nil }
func (s *stubImageTool) Call(ctx context.Context, args json.RawMessage) (any, error) {
	return &stubImageResult{Summary: "a red square", images: []llm.ImagePart{s.part}}, nil
}
func (s *stubImageTool) PromptSection() string      { return "" }
func (s *stubImageTool) PromptCategory() string     { return "filesystem" }
func (s *stubImageTool) PromptOrder() int           { return 11 }
func (s *stubImageTool) PromptTemplateName() string { return "" }
func (s *stubImageTool) ParallelSafe() bool         { return true }

var _ tools.ImageCarrier = (*stubImageResult)(nil)

func TestReadImageAttachesFollowerMessage(t *testing.T) {
	part := llm.ImagePart{Path: "/tmp/shot.png", MediaType: "image/png", Width: 64, Height: 64, Data: []byte("pixels")}
	client := newFakeClient(
		calls(toolCall("call-1", "ReadImage", map[string]any{"path": "shot.png"})),
		answer("it is red"),
	)
	r, _ := newTestRunner(t, testConfig(), client, &stubImageTool{part: part})
	res, err := r.Run(context.Background(), RunConfig{
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "what color?"}},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	// The second request carries the tool result plus the follower image.
	reqs := client.requests
	if len(reqs) < 2 {
		t.Fatalf("got %d requests, want at least 2", len(reqs))
	}
	msgs := reqs[1].Messages
	var toolMsg, followMsg *llm.Message
	for i := range msgs {
		if msgs[i].Role == llm.RoleTool {
			toolMsg = &msgs[i]
		}
	}
	for i := range msgs {
		if msgs[i].Role == llm.RoleUser && len(msgs[i].Images) > 0 {
			followMsg = &msgs[i]
		}
	}
	if toolMsg == nil {
		t.Fatal("no tool message in second request")
	}
	if len(toolMsg.Images) != 0 {
		t.Errorf("tool message carries %d images, want none (text only)", len(toolMsg.Images))
	}
	if !strings.Contains(toolMsg.Content, "red square") {
		t.Errorf("tool content = %q", toolMsg.Content)
	}
	if followMsg == nil {
		t.Fatal("no follower user message with images")
	}
	if len(followMsg.Images) != 1 || followMsg.Images[0].Path != "/tmp/shot.png" {
		t.Errorf("follower images = %+v", followMsg.Images)
	}
	if res.Stats == nil || len(res.FinalMessages) == 0 {
		t.Error("run produced no result")
	}
	// No pixels leak into the persisted text: the tool content is JSON.
	var decoded map[string]any
	if err := json.Unmarshal([]byte(toolMsg.Content), &decoded); err != nil {
		t.Errorf("tool content is not JSON: %v", err)
	}
}

func TestImageContextGuardFailsEarly(t *testing.T) {
	cfg := testConfig()
	cfg.LLM.Context = 1000 // smaller than the image estimate alone
	part := llm.ImagePart{Path: "/tmp/big.png", MediaType: "image/png", Width: 2048, Height: 2048, Size: 1 << 20, Data: []byte("pixels")}
	client := newFakeClient(answer("unreachable"))
	r, out := newTestRunner(t, cfg, client, &stubImageTool{part: part})
	_, err := r.Run(context.Background(), RunConfig{
		Messages: []llm.Message{{
			Role:    llm.RoleUser,
			Content: "look",
			Images:  []llm.ImagePart{part},
		}},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if client.callCount() != 0 {
		t.Errorf("model was called %d times, want 0 (fail before the wire)", client.callCount())
	}
	if !strings.Contains(out.String(), "images need") {
		t.Errorf("no early-budget error in output:\n%s", out.String())
	}
}

// roles is each message's role, with the id of a tool result and "+image" on
// a message with a picture.
func roles(msgs []llm.Message) string {
	var parts []string
	for _, m := range msgs {
		s := string(m.Role)
		if m.ToolCallID != "" {
			s += ":" + m.ToolCallID
		}
		if len(m.Images) > 0 {
			s += "+image"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " ")
}

// The reply of 8 December's write-up asked for ReadImage, ReadImage, Read and
// Read together. Both the next request and the session file have the two
// pictures after all four results.
func TestPicturesFollowTheReplysLastResult(t *testing.T) {
	part := llm.ImagePart{Path: "/tmp/frame.jpg", MediaType: "image/jpeg", Width: 1568, Height: 882, Data: []byte("pixels")}
	client := newFakeClient(
		calls(
			toolCall("img1", "ReadImage", map[string]any{"path": "evening.png"}),
			toolCall("img2", "ReadImage", map[string]any{"path": "midday.png"}),
			toolCall("read1", "Read", map[string]any{"arg": "project.md"}),
			toolCall("read2", "Read", map[string]any{"arg": "live.md"}),
		),
		answer("two programs"),
	)
	r, _ := newTestRunner(t, testConfig(), client, &stubImageTool{part: part}, &scriptedTool{name: "Read"})
	var written []llm.Message
	r.SetPersist(func(batch []llm.Message) error {
		written = append(written, batch...)
		return nil
	}, nil)
	if _, err := r.Run(context.Background(), RunConfig{Messages: userStart("what is on screen?")}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(client.requests) != 2 {
		t.Fatalf("got %d requests, want 2", len(client.requests))
	}
	want := "user assistant tool:img1 tool:img2 tool:read1 tool:read2 user+image user+image"
	if got := roles(client.requests[1].Messages); got != want {
		t.Errorf("second request:\n got %s\nwant %s", got, want)
	}
	if got := roles(written); !strings.HasPrefix(got, "assistant tool:img1 tool:img2 tool:read1 tool:read2 user+image user+image") {
		t.Errorf("session file:\n got %s\nwant the pictures after the four results", got)
	}
}

// A refused request with pictures in it goes again without them, the model is
// told which it has not seen, and the terminal and the log say so.
func TestRefusedPicturesAreLeftOut(t *testing.T) {
	part := llm.ImagePart{Path: "/tmp/frame.jpg", MediaType: "image/jpeg", Width: 1568, Height: 882, Size: 207962, Data: []byte("pixels")}
	refusal := &llm.StatusError{
		Code: 400,
		Body: []byte(`{"error":{"message":"The request contains invalid parameters."}}`),
		Sent: "3 messages, 1 image (203KB), 1KB of text: [0] user 10B; ...",
	}
	client := newFakeClient(
		calls(
			toolCall("img1", "ReadImage", map[string]any{"path": "evening.png"}),
			toolCall("read1", "Read", map[string]any{"arg": "project.md"}),
		),
		scriptStep{err: refusal},
		answer("done without the picture"),
	)
	r, out := newTestRunner(t, testConfig(), client, &stubImageTool{part: part}, &scriptedTool{name: "Read"})
	logPath := filepath.Join(t.TempDir(), "kvit-coder.log")
	logger, err := NewLogger(logPath, false)
	if err != nil {
		t.Fatalf("NewLogger: %v", err)
	}
	r.logger = logger
	var written []llm.Message
	r.SetPersist(func(batch []llm.Message) error {
		for _, m := range batch {
			m.Images = append([]llm.ImagePart(nil), m.Images...)
			written = append(written, m)
		}
		return nil
	}, nil)

	res, err := r.Run(context.Background(), RunConfig{Messages: userStart("look")})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Failure != nil {
		t.Fatalf("turn failed: %v", res.Failure)
	}
	if len(client.requests) != 3 {
		t.Fatalf("got %d requests, want 3 (tools, refused, sent again)", len(client.requests))
	}
	again := client.requests[2].Messages
	if got, want := roles(again), "user assistant tool:img1 tool:read1 user"; got != want {
		t.Errorf("request sent again:\n got %s\nwant %s", got, want)
	}
	note := again[len(again)-1].Content
	if !strings.Contains(note, "Not sent") || !strings.Contains(note, "You have not seen it") || !strings.Contains(note, "invalid parameters") {
		t.Errorf("the model is not told the picture was left out:\n%s", note)
	}
	// The results are what the tools returned, not the "server error"
	// placeholder of the retries for a refusal with no pictures.
	for _, m := range again {
		if m.Role == llm.RoleTool && strings.Contains(m.Content, "Server error") {
			t.Errorf("tool result was replaced: %s", m.Content)
		}
	}
	// The session file keeps the picture, so a later turn sends it again.
	if got := roles(written); !strings.HasPrefix(got, "assistant tool:img1 tool:read1 user+image") {
		t.Errorf("session file:\n got %s\nwant the picture kept", got)
	}
	for _, m := range written {
		if strings.Contains(m.Content, "Not sent") {
			t.Errorf("the session file has the note for this request: %s", m.Content)
		}
	}
	if !strings.Contains(out.String(), "request with 1 picture refused (API error 400); sending it again without it") {
		t.Errorf("standard error does not say the picture was left out:\n%s", out.String())
	}
	_ = logger.Close()
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	for _, want := range []string{`"msg":"request refused"`, `"status":400`, `"message":"The request contains invalid parameters."`, `"sent":"3 messages, 1 image`} {
		if !strings.Contains(string(log), want) {
			t.Errorf("log lacks %s:\n%s", want, log)
		}
	}
}

func TestTrailingResultsPassOverPicturesAndReminders(t *testing.T) {
	msgs := []llm.Message{
		{Role: llm.RoleUser, Content: "go"},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "a"}, {ID: "b"}}},
		{Role: llm.RoleTool, ToolCallID: "a"},
		{Role: llm.RoleTool, ToolCallID: "b"},
		toolImageMessage("ReadImage", []llm.ImagePart{{Path: "/tmp/a.jpg"}}),
		{Role: llm.RoleUser, Content: "<system-reminder>\nBackground process bg1 exited with status 0.\n</system-reminder>"},
	}
	got := trailingResults(msgs)
	if len(got) != 2 || got[0] != 3 || got[1] != 2 {
		t.Errorf("trailingResults = %v, want [3 2]", got)
	}
	if got := trailingResults(msgs[:1]); len(got) != 0 {
		t.Errorf("trailingResults of a prompt = %v, want none", got)
	}
}
