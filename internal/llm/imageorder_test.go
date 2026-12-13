package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// frame is a picture as ReadImage leaves it after HydrateImages: a reference
// to the normalized copy plus its bytes.
func frame(name string) ImagePart {
	return ImagePart{Path: "/tmp/" + name, MediaType: "image/jpeg", Width: 1568, Height: 882, Size: 207962, Data: []byte("jpeg-" + name)}
}

func call(id, name string) ToolCall {
	return ToolCall{ID: id, Type: "function", Function: ToolCallFunction{Name: name, Arguments: `{"path":"` + id + `"}`}}
}

// failedTurnOldOrder is the turn of 8 December's write-up as kvit-coder 0.7.6
// wrote it: one reply asking for ReadImage, ReadImage, Read and Read, each
// picture written straight after its own tool's result.
func failedTurnOldOrder() []Message {
	return []Message{
		{Role: RoleSystem, Content: "system prompt"},
		{Role: RoleUser, Content: "Read flow-prompt.md and produce the daily work report"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{
			call("img1", "ReadImage"), call("img2", "ReadImage"), call("read1", "Read"), call("read2", "Read"),
		}},
		{Role: RoleTool, ToolCallID: "img1", Name: "ReadImage", Content: `{"success": true}`},
		{Role: RoleUser, Content: "[Attachment from ReadImage: the following image(s).]", Images: []ImagePart{frame("evening.jpg")}},
		{Role: RoleTool, ToolCallID: "img2", Name: "ReadImage", Content: `{"success": true}`},
		{Role: RoleUser, Content: "[Attachment from ReadImage: the following image(s).]", Images: []ImagePart{frame("midday.jpg")}},
		{Role: RoleTool, ToolCallID: "read1", Name: "Read", Content: "project record"},
		{Role: RoleTool, ToolCallID: "read2", Name: "Read", Content: "live state"},
		{Role: RoleUser, Content: "call no tool and reply OK"},
	}
}

// shape is each message's role, with the id of a tool result and "+image" on
// a message with a picture, so an order reads at a glance in a failure.
func shape(msgs []Message) string {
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

func TestAttachmentsAfterResultsMovesPicturesAfterTheReplysResults(t *testing.T) {
	got := shape(AttachmentsAfterResults(failedTurnOldOrder()))
	want := "system user assistant tool:img1 tool:img2 tool:read1 tool:read2 user+image user+image user"
	if got != want {
		t.Errorf("order sent:\n got %s\nwant %s", got, want)
	}
}

func TestAttachmentsAfterResultsLeavesTheNewOrderAlone(t *testing.T) {
	msgs := AttachmentsAfterResults(failedTurnOldOrder())
	again := AttachmentsAfterResults(msgs)
	if &again[0] != &msgs[0] {
		t.Error("a history already in order was copied; it should be returned as it is")
	}
	if shape(again) != shape(msgs) {
		t.Errorf("order changed:\n got %s\nwant %s", shape(again), shape(msgs))
	}
}

func TestAttachmentsAfterResultsEachReplyOnItsOwn(t *testing.T) {
	msgs := []Message{
		{Role: RoleUser, Content: "go"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{call("a", "ReadImage"), call("b", "Read")}},
		{Role: RoleTool, ToolCallID: "a", Content: "ok"},
		{Role: RoleUser, Content: "[Attachment]", Images: []ImagePart{frame("a.jpg")}},
		{Role: RoleTool, ToolCallID: "b", Content: "ok"},
		// The next reply's results stay with the next reply.
		{Role: RoleAssistant, ToolCalls: []ToolCall{call("c", "ReadImage"), call("d", "Read")}},
		{Role: RoleTool, ToolCallID: "c", Content: "ok"},
		{Role: RoleUser, Content: "[Attachment]", Images: []ImagePart{frame("c.jpg")}},
		{Role: RoleTool, ToolCallID: "d", Content: "ok"},
		{Role: RoleAssistant, Content: "done"},
	}
	got := shape(AttachmentsAfterResults(msgs))
	want := "user assistant tool:a tool:b user+image assistant tool:c tool:d user+image assistant"
	if got != want {
		t.Errorf("order sent:\n got %s\nwant %s", got, want)
	}
}

// A turn that stopped between two calls of a reply, in the old order, gets the
// missing call's result among the reply's results, before the pictures.
func TestAttachmentsAfterResultsBeforeStoppedCallNotes(t *testing.T) {
	msgs := []Message{
		{Role: RoleUser, Content: "go"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{call("a", "ReadImage"), call("b", "Read"), call("c", "Read")}},
		{Role: RoleTool, ToolCallID: "a", Content: "ok"},
		{Role: RoleUser, Content: "[Attachment]", Images: []ImagePart{frame("a.jpg")}},
		{Role: RoleTool, ToolCallID: "b", Content: "ok"},
		{Role: RoleUser, Content: "go on"},
	}
	got := shape(AnswerUnansweredCalls(AttachmentsAfterResults(msgs)))
	want := "user assistant tool:a tool:b tool:c user+image user"
	if got != want {
		t.Errorf("order sent:\n got %s\nwant %s", got, want)
	}
}

// captureServer answers every request with status and body and keeps the
// last request body it was sent.
func captureServer(t *testing.T, status int, body string) (*httptest.Server, *[]byte) {
	t.Helper()
	var last []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		last, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	return server, &last
}

const responsesOK = `{"id":"resp_1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"OK"}]}]}`

// The request kvit-coder builds over the Responses API for the failed turn,
// from a history in the old order: the two pictures come after all four tool
// results.
func TestResponsesRequestHasPicturesAfterTheResults(t *testing.T) {
	server, sent := captureServer(t, http.StatusOK, responsesOK)
	client := NewClient(server.URL, "k", WithBackend(BackendResponses), WithMaxRetries(0))
	if _, err := client.Chat(context.Background(), ChatRequest{Model: "m", Messages: failedTurnOldOrder()}); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	var body struct {
		Input []struct {
			Type    string          `json:"type"`
			Role    string          `json:"role"`
			CallID  string          `json:"call_id"`
			Content json.RawMessage `json:"content"`
		} `json:"input"`
	}
	if err := json.Unmarshal(*sent, &body); err != nil {
		t.Fatalf("request body: %v", err)
	}
	var got []string
	for _, item := range body.Input {
		s := item.Type
		if item.Role != "" {
			s += ":" + item.Role
		}
		if item.CallID != "" {
			s += ":" + item.CallID
		}
		if strings.Contains(string(item.Content), `"input_image"`) {
			s += "+image"
		}
		got = append(got, s)
	}
	want := []string{
		"message:system", "message:user",
		"function_call:img1", "function_call:img2", "function_call:read1", "function_call:read2",
		"function_call_output:img1", "function_call_output:img2", "function_call_output:read1", "function_call_output:read2",
		"message:user+image", "message:user+image",
		"message:user",
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("input items:\n got %s\nwant %s", strings.Join(got, " "), strings.Join(want, " "))
	}
}

// Chat completions refuses any message between an assistant message's tool
// calls and their results, so the same order holds there.
func TestChatCompletionsRequestHasPicturesAfterTheResults(t *testing.T) {
	server, sent := captureServer(t, http.StatusOK, `{"choices":[{"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}]}`)
	client := NewClient(server.URL, "k", WithMaxRetries(0))
	if _, err := client.Chat(context.Background(), ChatRequest{Model: "m", Messages: failedTurnOldOrder()}); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	var body struct {
		Messages []struct {
			Role       string          `json:"role"`
			ToolCallID string          `json:"tool_call_id"`
			Content    json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(*sent, &body); err != nil {
		t.Fatalf("request body: %v", err)
	}
	var got []string
	for _, m := range body.Messages {
		s := m.Role
		if m.ToolCallID != "" {
			s += ":" + m.ToolCallID
		}
		if strings.Contains(string(m.Content), `"image_url"`) {
			s += "+image"
		}
		got = append(got, s)
	}
	want := "system user assistant tool:img1 tool:img2 tool:read1 tool:read2 user+image user+image user"
	if strings.Join(got, " ") != want {
		t.Errorf("messages:\n got %s\nwant %s", strings.Join(got, " "), want)
	}
}

// A refused request comes back with its messages described on the error, as
// they were sent and without their content.
func TestRefusedRequestIsDescribedOnTheError(t *testing.T) {
	server, _ := captureServer(t, http.StatusBadRequest,
		`{"error":{"message":"The request contains invalid parameters. Check the request body for any errors or inconsistencies."}}`)
	client := NewClient(server.URL, "k", WithBackend(BackendResponses), WithMaxRetries(0))
	_, err := client.Chat(context.Background(), ChatRequest{Model: "m", Messages: failedTurnOldOrder()})
	var status *StatusError
	if !errors.As(err, &status) {
		t.Fatalf("err = %v, want a StatusError", err)
	}
	if status.Code != http.StatusBadRequest {
		t.Errorf("code = %d", status.Code)
	}
	for _, want := range []string{
		"10 messages, 2 images (406KB)",
		"[2] assistant 0B 4 calls",
		"[6] tool 10B",
		"[7] user 52B + image 1568x882 203KB",
		"[8] user 52B + image 1568x882 203KB",
	} {
		if !strings.Contains(status.Sent, want) {
			t.Errorf("description lacks %q:\n%s", want, status.Sent)
		}
	}
	for _, content := range []string{"project record", "flow-prompt", "jpeg-"} {
		if strings.Contains(status.Sent, content) {
			t.Errorf("description has the content %q:\n%s", content, status.Sent)
		}
	}
}

func TestDescribeMessagesEmpty(t *testing.T) {
	if got := DescribeMessages(nil); got != "0 messages, 0B of text" {
		t.Errorf("DescribeMessages(nil) = %q", got)
	}
}
