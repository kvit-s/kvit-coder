package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// This file reads a reply the endpoint sends as it is written (server-sent
// events) and puts it back together as the JSON the same endpoint sends for a
// reply asked for whole, so everything after postJSON reads one form.
//
// What streaming is for here is the time limit. A reply asked for whole
// arrives in one piece at its end, so nothing tells a model that has been
// writing for ten minutes from an endpoint that will never answer, and a
// limit on the request throws the first away with the second. While a reply
// streams, the limit is on silence (WithTimeout) and a long reply is let
// finish.

// maxStreamedReply is the longest one streamed reply may take in all. It is
// for an endpoint that keeps a connection open with keep-alive comments and
// never finishes: those count as data, so the limit on silence never ends it.
const maxStreamedReply = time.Hour

// errCutOff is a streamed reply whose connection closed before its end.
var errCutOff = errors.New("the connection closed before the reply was complete")

// WithStreaming asks for replies as they are written, so that WithTimeout
// bounds how long the endpoint may be silent rather than how long a reply may
// take. Without it every reply is asked for whole.
func WithStreaming(on bool) Option {
	return func(c *Client) { c.stream = on }
}

// streamedReply collects the events of one reply.
type streamedReply interface {
	// event takes one event: its name, "" where the protocol has none, and
	// its data, valid only during the call. It reports true once the reply is
	// complete. An error of type *streamedError is the endpoint's own.
	event(name string, data []byte) (bool, error)
	// closed says the connection ended with no further event, and reports
	// whether the reply is complete all the same.
	closed() bool
	// body is the reply as the endpoint would have sent it whole.
	body() ([]byte, error)
}

// send posts a request built by build and returns the reply's JSON. When the
// client streams, build is asked for a streamed request and reply collects
// it. An endpoint that refuses a request because it asks for a stream is
// asked again without one, then and for the rest of the client's life.
func (c *Client) send(ctx context.Context, path string, build func(stream bool) (*requestBody, error), reply func() streamedReply) ([]byte, bool, error) {
	stream := c.stream && !c.streamRefused.Load()
	if !stream {
		reply = nil
	}
	body, err := build(stream)
	if err != nil {
		return nil, false, fmt.Errorf("marshal request: %w", err)
	}
	data, truncated, err := c.postJSON(ctx, path, body, reply)
	if err == nil || !stream || !refusesStreaming(err) {
		return data, truncated, err
	}
	c.streamRefused.Store(true)
	if body, err = build(false); err != nil {
		return nil, false, fmt.Errorf("marshal request: %w", err)
	}
	return c.postJSON(ctx, path, body, nil)
}

// refusesStreaming reports whether err is the endpoint refusing a request for
// asking for a stream.
func refusesStreaming(err error) bool {
	var status *StatusError
	if !errors.As(err, &status) {
		return false
	}
	if status.Code != http.StatusBadRequest && status.Code != http.StatusUnprocessableEntity {
		return false
	}
	return strings.Contains(strings.ToLower(providerMessage(status.Body)), "stream")
}

// watch bounds one attempt of a streamed request: the context it returns is
// cancelled after c.client.Timeout without a call of heard, or after
// maxStreamedReply in all, with a cause that says which. stop releases it.
func (c *Client) watch(ctx context.Context) (attempt context.Context, heard, stop func()) {
	attempt, cancel := context.WithCancelCause(ctx)
	quiet := c.client.Timeout
	silence := time.AfterFunc(quiet, func() {
		cancel(fmt.Errorf("nothing came from the endpoint for %s", quiet))
	})
	total := time.AfterFunc(max(maxStreamedReply, quiet), func() {
		cancel(fmt.Errorf("the reply was not complete after %s", max(maxStreamedReply, quiet)))
	})
	return attempt, func() { silence.Reset(quiet) }, func() {
		silence.Stop()
		total.Stop()
		cancel(nil)
	}
}

// heardReader tells heard about every read that brought data.
type heardReader struct {
	r     io.Reader
	heard func()
}

func (h heardReader) Read(p []byte) (int, error) {
	n, err := h.r.Read(p)
	if n > 0 {
		h.heard()
	}
	return n, err
}

// isEventStream reports whether a response is a stream of events. An endpoint
// may answer a request for a stream with the whole reply as JSON.
func isEventStream(resp *http.Response) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type"))), "text/event-stream")
}

// readStream reads r into reply and returns the reply's JSON.
func readStream(r io.Reader, reply streamedReply) ([]byte, error) {
	done, err := readEvents(r, reply.event)
	var refused *streamedError
	if errors.As(err, &refused) {
		return nil, err
	}
	if !done && !reply.closed() {
		if err == nil || errors.Is(err, io.ErrUnexpectedEOF) {
			err = errCutOff
		}
		return nil, err
	}
	return reply.body()
}

// readEvents calls on for each event of r until it reports true or fails, and
// returns what it reported last. Reaching the end of r is not an error.
func readEvents(r io.Reader, on func(name string, data []byte) (bool, error)) (bool, error) {
	br := bufio.NewReader(r)
	var line, data bytes.Buffer
	var name string
	for {
		line.Reset()
		var readErr error
		for {
			chunk, err := br.ReadSlice('\n')
			line.Write(chunk)
			if err == bufio.ErrBufferFull {
				continue
			}
			readErr = err
			break
		}
		text := bytes.TrimRight(line.Bytes(), "\r\n")
		switch {
		case len(text) > 0:
			field, value, _ := bytes.Cut(text, []byte(":"))
			value = bytes.TrimPrefix(value, []byte(" "))
			switch string(field) {
			case "event":
				name = string(value)
			case "data":
				if data.Len() > 0 {
					data.WriteByte('\n')
				}
				data.Write(value)
			}
		case data.Len() > 0:
			done, err := on(name, data.Bytes())
			if done || err != nil {
				return done, err
			}
			fallthrough
		default:
			name = ""
			data.Reset()
		}
		if readErr != nil {
			if readErr != io.EOF {
				return false, readErr
			}
			// The last event may come without the blank line that ends one.
			if data.Len() > 0 {
				return on(name, data.Bytes())
			}
			return false, nil
		}
	}
}

// streamedError is an error the endpoint sent after its 200, in place of the
// rest of the reply. status is the HTTP status it stands for, so that it is
// retried, or not, as the same failure is when it comes before the reply; 0
// is an error no retry would help.
type streamedError struct {
	status int
	body   []byte
}

func (e *streamedError) Error() string { return "API error: " + providerMessage(e.body) }

// newStreamedError reads the error object of an event. raw is the object
// itself: {"code": ..., "type": ..., "message": ...}.
func newStreamedError(raw json.RawMessage) *streamedError {
	var e struct {
		Code json.RawMessage `json:"code"`
		Type string          `json:"type"`
	}
	_ = json.Unmarshal(raw, &e)
	code := strings.Trim(string(e.Code), `"`)
	if code == "null" {
		code = ""
	}
	return &streamedError{
		status: streamedErrorStatus(code, e.Type),
		body:   append(append([]byte(`{"error":`), raw...), '}'),
	}
}

func streamedErrorStatus(code, kind string) int {
	if n, err := strconv.Atoi(code); err == nil && n >= 400 && n < 600 {
		return n
	}
	if code == "" {
		code = kind
	}
	code = strings.ToLower(code)
	if code == "" || code == "error" {
		return http.StatusBadGateway
	}
	for _, w := range []string{"rate_limit", "too_many_requests"} {
		if strings.Contains(code, w) {
			return http.StatusTooManyRequests
		}
	}
	for _, w := range []string{"server_error", "overloaded", "internal", "api_error", "timeout", "unavailable", "upstream"} {
		if strings.Contains(code, w) {
			return http.StatusBadGateway
		}
	}
	return 0
}

// responsesStream collects a Responses API reply. Its last event has the
// whole reply; the items are kept beside it because some gateways leave that
// event's output empty.
type responsesStream struct {
	whole json.RawMessage
	items []json.RawMessage
}

func (s *responsesStream) event(name string, data []byte) (bool, error) {
	if name == "" {
		var kind struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(data, &kind) != nil {
			return false, nil
		}
		name = kind.Type
	}
	switch name {
	case "response.output_item.done":
		var e struct {
			Item json.RawMessage `json:"item"`
		}
		if err := json.Unmarshal(data, &e); err != nil {
			return false, fmt.Errorf("decode %s: %w", name, err)
		}
		s.items = append(s.items, e.Item)
	case "response.completed", "response.incomplete":
		var e struct {
			Response json.RawMessage `json:"response"`
		}
		if err := json.Unmarshal(data, &e); err != nil {
			return false, fmt.Errorf("decode %s: %w", name, err)
		}
		s.whole = e.Response
		return true, nil
	case "response.failed":
		var e struct {
			Response struct {
				Error json.RawMessage `json:"error"`
			} `json:"response"`
		}
		_ = json.Unmarshal(data, &e)
		return false, newStreamedError(errorObject(e.Response.Error))
	case "error":
		return false, newStreamedError(errorIn(data))
	}
	return false, nil
}

func (s *responsesStream) closed() bool { return false }

func (s *responsesStream) body() ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(s.whole, &fields); err != nil {
		return nil, fmt.Errorf("decode the reply's last event: %w", err)
	}
	var output []json.RawMessage
	_ = json.Unmarshal(fields["output"], &output)
	if len(output) > 0 || len(s.items) == 0 {
		return s.whole, nil
	}
	items, err := json.Marshal(s.items)
	if err != nil {
		return nil, err
	}
	fields["output"] = items
	return json.Marshal(fields)
}

// errorIn is the error object of an error event, which has it under "error"
// or is the object itself.
func errorIn(data []byte) json.RawMessage {
	var e struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(data, &e) == nil && len(e.Error) > 0 && string(e.Error) != "null" {
		return errorObject(e.Error)
	}
	return errorObject(data)
}

// errorObject is raw where it is a JSON object, and otherwise an object with
// raw's text as its message. The result does not share raw's memory.
func errorObject(raw json.RawMessage) json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) == nil && fields != nil {
		return bytes.Clone(raw)
	}
	var text string
	if json.Unmarshal(raw, &text) != nil {
		text = string(raw)
	}
	if strings.TrimSpace(text) == "" || text == "null" {
		text = "the endpoint reported an error and no reason"
	}
	out, _ := json.Marshal(map[string]string{"message": text})
	return out
}

// chatStream collects a chat-completions reply, whose events each have a
// piece of the message.
type chatStream struct {
	id, model   string
	role        string
	content     strings.Builder
	thinking    strings.Builder // reasoning_content
	reasoning   strings.Builder // reasoning, the other spelling
	calls       []*chatStreamCall
	byIndex     map[int]*chatStreamCall
	finish      string
	choiceError *ChoiceError
	usage       json.RawMessage
}

type chatStreamCall struct {
	id, name string
	args     strings.Builder
}

func (s *chatStream) event(_ string, data []byte) (bool, error) {
	if string(bytes.TrimSpace(data)) == "[DONE]" {
		return true, nil
	}
	var e struct {
		ID      string          `json:"id"`
		Model   string          `json:"model"`
		Error   json.RawMessage `json:"error"`
		Usage   json.RawMessage `json:"usage"`
		Choices []struct {
			Index int `json:"index"`
			Delta struct {
				Role             string          `json:"role"`
				Content          json.RawMessage `json:"content"`
				ReasoningContent string          `json:"reasoning_content"`
				Reasoning        string          `json:"reasoning"`
				ToolCalls        []struct {
					Index    *int   `json:"index"`
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"delta"`
			FinishReason string       `json:"finish_reason"`
			Error        *ChoiceError `json:"error"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &e); err != nil {
		return false, fmt.Errorf("decode a piece of the reply: %w (%s)", err, bodyPreview(data))
	}
	if len(e.Error) > 0 && string(e.Error) != "null" {
		return false, newStreamedError(errorObject(e.Error))
	}
	if e.ID != "" {
		s.id = e.ID
	}
	if e.Model != "" {
		s.model = e.Model
	}
	if len(e.Usage) > 0 && string(e.Usage) != "null" {
		s.usage = e.Usage
	}
	for _, choice := range e.Choices {
		if choice.Index != 0 {
			continue
		}
		if choice.Delta.Role != "" {
			s.role = choice.Delta.Role
		}
		s.content.WriteString(messageTextFromContent(choice.Delta.Content))
		s.thinking.WriteString(choice.Delta.ReasoningContent)
		s.reasoning.WriteString(choice.Delta.Reasoning)
		for _, part := range choice.Delta.ToolCalls {
			call := s.call(part.Index, part.ID, part.Function.Name)
			if call.id == "" {
				call.id = part.ID
			}
			if call.name == "" {
				call.name = part.Function.Name
			}
			call.args.WriteString(part.Function.Arguments)
		}
		if choice.FinishReason != "" {
			s.finish = choice.FinishReason
		}
		if choice.Error != nil {
			s.choiceError = choice.Error
		}
	}
	return false, nil
}

// call is the call a piece belongs to. Pieces of one call share an index, and
// only the first has its id and name. A piece that names a tool under an id
// of its own opens a call even where its index is taken or missing, which is
// how some endpoints send several calls at once.
func (s *chatStream) call(index *int, id, name string) *chatStreamCall {
	var at int
	switch {
	case index != nil:
		at = *index
	case id == "" && len(s.calls) > 0:
		return s.calls[len(s.calls)-1]
	default:
		at = len(s.calls)
		for _, c := range s.calls {
			if c.id == id {
				return c
			}
		}
	}
	if c := s.byIndex[at]; c != nil && (id == "" || c.id == "" || c.id == id || name == "") {
		return c
	}
	if s.byIndex == nil {
		s.byIndex = map[int]*chatStreamCall{}
	}
	c := &chatStreamCall{}
	s.calls = append(s.calls, c)
	s.byIndex[at] = c
	return c
}

// closed: the reply has its finish reason in the message's last piece, so an
// endpoint that closes without the [DONE] that should follow has sent all of
// it.
func (s *chatStream) closed() bool { return s.finish != "" }

func (s *chatStream) body() ([]byte, error) {
	msg := Message{Role: MessageRole(s.role), Content: s.content.String(), ReasoningContent: s.thinking.String()}
	if msg.Role == "" {
		msg.Role = RoleAssistant
	}
	if msg.ReasoningContent == "" {
		msg.ReasoningContent = s.reasoning.String()
	}
	for _, c := range s.calls {
		msg.ToolCalls = append(msg.ToolCalls, ToolCall{
			ID: c.id, Type: "function",
			Function: ToolCallFunction{Name: c.name, Arguments: c.args.String()},
		})
	}
	out := struct {
		ID      string          `json:"id"`
		Model   string          `json:"model"`
		Choices []Choice        `json:"choices"`
		Usage   json.RawMessage `json:"usage,omitempty"`
	}{ID: s.id, Model: s.model, Usage: s.usage}
	out.Choices = []Choice{{Message: msg, FinishReason: s.finish, Error: s.choiceError}}
	return json.Marshal(out)
}

// messagesStream collects a reply of Claude's Messages API: a list of blocks,
// each opened, added to and closed by its own events.
type messagesStream struct {
	reply  messagesResponse
	blocks map[int]*messagesStreamBlock
}

type messagesStreamBlock struct {
	kind, id, name, data      string
	text, thinking, signature strings.Builder
	input                     strings.Builder
	whole                     json.RawMessage // an input that came with the block's opening
}

func (s *messagesStream) event(name string, data []byte) (bool, error) {
	var e struct {
		Type    string `json:"type"`
		Index   int    `json:"index"`
		Message struct {
			Usage struct {
				InputTokens  int `json:"input_tokens"`
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
		} `json:"message"`
		Block struct {
			Type      string          `json:"type"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Text      string          `json:"text"`
			Thinking  string          `json:"thinking"`
			Signature string          `json:"signature"`
			Data      string          `json:"data"`
			Input     json.RawMessage `json:"input"`
		} `json:"content_block"`
		Delta struct {
			Text        string `json:"text"`
			PartialJSON string `json:"partial_json"`
			Thinking    string `json:"thinking"`
			Signature   string `json:"signature"`
			StopReason  string `json:"stop_reason"`
		} `json:"delta"`
		Usage *struct {
			InputTokens  int             `json:"input_tokens"`
			OutputTokens int             `json:"output_tokens"`
			Cost         json.RawMessage `json:"cost"`
			OpenCode     json.RawMessage `json:"opencode"`
		} `json:"usage"`
	}
	if name == "ping" {
		return false, nil
	}
	if err := json.Unmarshal(data, &e); err != nil {
		return false, fmt.Errorf("decode a piece of the reply: %w (%s)", err, bodyPreview(data))
	}
	if e.Type == "" {
		e.Type = name
	}
	switch e.Type {
	case "message_start":
		s.reply.Usage.InputTokens = e.Message.Usage.InputTokens
		s.reply.Usage.OutputTokens = e.Message.Usage.OutputTokens
	case "content_block_start":
		b := &messagesStreamBlock{kind: e.Block.Type, id: e.Block.ID, name: e.Block.Name, data: e.Block.Data, whole: e.Block.Input}
		b.text.WriteString(e.Block.Text)
		b.thinking.WriteString(e.Block.Thinking)
		b.signature.WriteString(e.Block.Signature)
		if s.blocks == nil {
			s.blocks = map[int]*messagesStreamBlock{}
		}
		s.blocks[e.Index] = b
	case "content_block_delta":
		if b := s.blocks[e.Index]; b != nil {
			b.text.WriteString(e.Delta.Text)
			b.input.WriteString(e.Delta.PartialJSON)
			b.thinking.WriteString(e.Delta.Thinking)
			b.signature.WriteString(e.Delta.Signature)
		}
	case "message_delta":
		if e.Delta.StopReason != "" {
			s.reply.StopReason = e.Delta.StopReason
		}
		if e.Usage != nil {
			// The counts here are the reply's totals, not additions. Some
			// gateways know the prompt's size only now.
			if e.Usage.OutputTokens > 0 {
				s.reply.Usage.OutputTokens = e.Usage.OutputTokens
			}
			if e.Usage.InputTokens > 0 {
				s.reply.Usage.InputTokens = e.Usage.InputTokens
			}
			if len(e.Usage.OpenCode) > 0 {
				s.reply.Usage.Cost, s.reply.Usage.OpenCode = e.Usage.Cost, e.Usage.OpenCode
			}
		}
	case "message_stop":
		return true, nil
	case "error":
		return false, newStreamedError(errorIn(data))
	}
	return false, nil
}

func (s *messagesStream) closed() bool { return s.reply.StopReason != "" }

func (s *messagesStream) body() ([]byte, error) {
	order := make([]int, 0, len(s.blocks))
	for i := range s.blocks {
		order = append(order, i)
	}
	sort.Ints(order)
	reply := s.reply
	for _, i := range order {
		b := s.blocks[i]
		part := messagesPart{
			Type: b.kind, Text: b.text.String(), Thinking: b.thinking.String(),
			Signature: b.signature.String(), Data: b.data, ID: b.id, Name: b.name,
		}
		if b.kind == "tool_use" {
			part.Input = b.whole
			if b.input.Len() > 0 || len(b.whole) == 0 {
				// An input the output limit cut short is not JSON. toolInput
				// wraps it as text, so the tool answers that its arguments
				// are missing and half a command never runs.
				part.Input = toolInput(b.input.String())
			}
		}
		reply.Content = append(reply.Content, part)
	}
	return json.Marshal(reply)
}
