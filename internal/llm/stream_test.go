package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// sse writes events, each "name|data" or bare data, flushing after each.
func sse(w http.ResponseWriter, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	for _, e := range events {
		if name, data, ok := strings.Cut(e, "|"); ok && !strings.HasPrefix(e, "{") && !strings.HasPrefix(e, "[") {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data)
		} else {
			fmt.Fprintf(w, "data: %s\n\n", e)
		}
		w.(http.Flusher).Flush()
	}
}

// waitForClient sends event and then nothing until the client goes away, which
// the server only notices once the request has been read.
func waitForClient(w http.ResponseWriter, r *http.Request, event string) {
	_, _ = io.Copy(io.Discard, r.Body)
	sse(w, event)
	<-r.Context().Done()
}

func askStreamed(t *testing.T, backend string, handler http.HandlerFunc, opts ...Option) (*ChatResponse, error) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client := NewClient(server.URL, "key", append([]Option{WithBackend(backend), WithStreaming(true)}, opts...)...)
	return client.Chat(context.Background(), ChatRequest{Model: "m", Messages: []Message{{Role: RoleUser, Content: "hi"}}})
}

const responsesWhole = `{"id":"resp_1","model":"m","status":"completed","output":[` +
	`{"id":"rs_1","type":"reasoning","encrypted_content":"cipher","summary":[{"type":"summary_text","text":"thinking it over"}]},` +
	`{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"Checking both."}]},` +
	`{"id":"fc_1","type":"function_call","name":"Read","call_id":"call_1","arguments":"{\"path\":\"a.go\"}"},` +
	`{"id":"fc_2","type":"function_call","name":"Read","call_id":"call_2","arguments":"{\"path\":\"b.go\"}"}],` +
	`"usage":{"input_tokens":50,"output_tokens":20,"total_tokens":70}}`

const chatWhole = `{"id":"c1","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"Checking both.",` +
	`"reasoning_content":"thinking it over","tool_calls":[` +
	`{"id":"call_1","type":"function","function":{"name":"Read","arguments":"{\"path\":\"a.go\"}"}},` +
	`{"id":"call_2","type":"function","function":{"name":"Read","arguments":"{\"path\":\"b.go\"}"}}]},"finish_reason":"tool_calls"}],` +
	`"usage":{"prompt_tokens":50,"completion_tokens":20,"total_tokens":70}}`

const messagesWhole = `{"content":[{"type":"thinking","thinking":"thinking it over","signature":"signed"},` +
	`{"type":"text","text":"Checking both."},` +
	`{"type":"tool_use","id":"call_1","name":"Read","input":{"path":"a.go"}},` +
	`{"type":"tool_use","id":"call_2","name":"Read","input":{}}],` +
	`"stop_reason":"tool_use","usage":{"input_tokens":50,"output_tokens":20}}`

var chatEvents = []string{
	`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":null}}]}`,
	`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"reasoning_content":"thinking "}}]}`,
	`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"reasoning_content":"it over"}}]}`,
	`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"content":"Checking "}}]}`,
	`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"content":"both."}}]}`,
	`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"Read","arguments":""}}]}}]}`,
	`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"path\":"}}]}}]}`,
	`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"a.go\"}"}}]}}]}`,
	`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_2","type":"function","function":{"name":"Read","arguments":"{\"path\":\"b.go\"}"}}]}}]}`,
	`{"id":"c1","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
	`{"id":"c1","model":"m","choices":[],"usage":{"prompt_tokens":50,"completion_tokens":20,"total_tokens":70}}`,
	`[DONE]`,
}

var messagesEvents = []string{
	`message_start|{"type":"message_start","message":{"usage":{"input_tokens":50,"output_tokens":1}}}`,
	`content_block_start|{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
	`content_block_delta|{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"thinking it over"}}`,
	`content_block_delta|{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"signed"}}`,
	`content_block_stop|{"type":"content_block_stop","index":0}`,
	`ping|{"type":"ping"}`,
	`content_block_start|{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
	`content_block_delta|{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Checking both."}}`,
	`content_block_start|{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"call_1","name":"Read","input":{}}}`,
	`content_block_delta|{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"path\":"}}`,
	`content_block_delta|{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"\"a.go\"}"}}`,
	`content_block_start|{"type":"content_block_start","index":3,"content_block":{"type":"tool_use","id":"call_2","name":"Read","input":{}}}`,
	`message_delta|{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":20}}`,
	`message_stop|{"type":"message_stop"}`,
}

// A streamed reply comes out as the same reply does when it is sent whole.
func TestStreamedReplyEqualsTheWholeOne(t *testing.T) {
	completed := `response.completed|{"type":"response.completed","response":` + responsesWhole + `}`
	noOutput := strings.Replace(responsesWhole, responsesWhole[strings.Index(responsesWhole, `[`):strings.Index(responsesWhole, `],"usage"`)+1], `[]`, 1)
	var items []string
	var whole struct {
		Output []json.RawMessage `json:"output"`
	}
	if err := json.Unmarshal([]byte(responsesWhole), &whole); err != nil {
		t.Fatal(err)
	}
	for _, item := range whole.Output {
		items = append(items, `response.output_item.done|{"type":"response.output_item.done","item":`+string(item)+`}`)
	}
	started := `response.created|{"type":"response.created","response":{"id":"resp_1","output":[]}}`

	for _, tc := range []struct {
		name, backend, whole string
		events               []string
	}{
		{"responses", BackendResponses, responsesWhole, append(append([]string{started}, items...), completed)},
		{"responses with an empty last event", BackendResponses, responsesWhole,
			append(append([]string{started}, items...), `response.completed|{"type":"response.completed","response":`+noOutput+`}`)},
		{"responses without event names", BackendResponses, responsesWhole, []string{strings.SplitN(completed, "|", 2)[1]}},
		{"chat completions", BackendChatCompletions, chatWhole, chatEvents},
		{"chat completions closed without [DONE]", BackendChatCompletions, chatWhole, chatEvents[:len(chatEvents)-1]},
		{"messages", BackendMessages, messagesWhole, messagesEvents},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want, err := askStreamed(t, tc.backend, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.whole)
			})
			if err != nil {
				t.Fatalf("whole: %v", err)
			}
			var asked map[string]any
			got, err := askStreamed(t, tc.backend, func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewDecoder(r.Body).Decode(&asked)
				sse(w, tc.events...)
			})
			if err != nil {
				t.Fatalf("streamed: %v", err)
			}
			if asked["stream"] != true {
				t.Errorf("stream = %v, want true", asked["stream"])
			}
			if len(got.Choices) != 1 || len(got.Choices[0].Message.ToolCalls) != 2 {
				t.Fatalf("reply has no two calls: %+v", got)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("streamed reply differs\n got %+v\nwant %+v", got, want)
			}
		})
	}
}

// The limit is on silence: a reply that keeps arriving is let finish however
// long it takes, and one that stops arriving is given up.
func TestStreamedReplyIsBoundedBySilence(t *testing.T) {
	const quiet = 200 * time.Millisecond
	started := time.Now()
	resp, err := askStreamed(t, BackendChatCompletions, func(w http.ResponseWriter, _ *http.Request) {
		for range 8 {
			sse(w, `{"choices":[{"index":0,"delta":{"content":"x"}}]}`)
			time.Sleep(quiet / 4)
		}
		sse(w, `{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`, `[DONE]`)
	}, WithTimeout(quiet), WithMaxRetries(0))
	if err != nil {
		t.Fatalf("a reply longer than the limit was given up: %v", err)
	}
	if took := time.Since(started); took < quiet {
		t.Fatalf("the reply took %s, too short to test the limit", took)
	}
	if got := resp.Choices[0].Message.Content; got != "xxxxxxxx" {
		t.Errorf("content = %q", got)
	}

	_, err = askStreamed(t, BackendChatCompletions, func(w http.ResponseWriter, r *http.Request) {
		waitForClient(w, r, `{"choices":[{"index":0,"delta":{"content":"x"}}]}`)
	}, WithTimeout(quiet), WithMaxRetries(0))
	if err == nil || !strings.Contains(err.Error(), "nothing came from the endpoint for 200ms") {
		t.Errorf("a silent endpoint: err = %v", err)
	}
}

// A reply whose connection closes part-way is asked for again, and never
// taken for the whole of it.
func TestCutOffStreamIsRetried(t *testing.T) {
	for _, tc := range []struct {
		backend string
		events  []string
	}{
		{BackendChatCompletions, chatEvents},
		{BackendMessages, messagesEvents},
		{BackendResponses, []string{
			`response.output_item.done|{"item":{"type":"message","content":[{"type":"output_text","text":"half"}]}}`,
			`response.completed|{"response":` + responsesWhole + `}`,
		}},
	} {
		t.Run(tc.backend, func(t *testing.T) {
			t.Parallel()
			var asked atomic.Int32
			resp, err := askStreamed(t, tc.backend, func(w http.ResponseWriter, _ *http.Request) {
				if asked.Add(1) == 1 {
					sse(w, tc.events[:len(tc.events)/2]...)
					return
				}
				sse(w, tc.events...)
			})
			if err != nil {
				t.Fatal(err)
			}
			if asked.Load() != 2 || resp.Choices[0].Message.Content != "Checking both." {
				t.Errorf("asked %d times, content %q", asked.Load(), resp.Choices[0].Message.Content)
			}
		})
	}
}

// An endpoint that takes no streamed request is asked for whole replies from
// then on.
func TestStreamRefused(t *testing.T) {
	var streams []bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Stream  bool `json:"stream"`
			Options any  `json:"stream_options"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		streams = append(streams, body.Stream)
		if body.Stream || body.Options != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"stream_options is not supported"}}`)
			return
		}
		_, _ = io.WriteString(w, chatWhole)
	}))
	defer server.Close()
	client := NewClient(server.URL, "key", WithStreaming(true))
	for range 2 {
		if _, err := client.Chat(context.Background(), ChatRequest{Model: "m"}); err != nil {
			t.Fatal(err)
		}
	}
	if want := []bool{true, false, false}; !reflect.DeepEqual(streams, want) {
		t.Errorf("stream was %v, want %v", streams, want)
	}
}

// An error in the stream is handled as the same error before the reply is.
func TestErrorInTheStream(t *testing.T) {
	t.Run("one that passes is retried", func(t *testing.T) {
		var asked atomic.Int32
		_, err := askStreamed(t, BackendResponses, func(w http.ResponseWriter, _ *http.Request) {
			if asked.Add(1) == 1 {
				sse(w, `response.failed|{"response":{"status":"failed","error":{"code":"server_error","message":"try again"}}}`)
				return
			}
			sse(w, `response.completed|{"response":`+responsesWhole+`}`)
		})
		if err != nil || asked.Load() != 2 {
			t.Errorf("asked %d times, err = %v", asked.Load(), err)
		}
	})
	t.Run("one that stays is not", func(t *testing.T) {
		var asked atomic.Int32
		_, err := askStreamed(t, BackendResponses, func(w http.ResponseWriter, _ *http.Request) {
			asked.Add(1)
			sse(w, `error|{"type":"error","code":"content_policy_violation","message":"not that"}`)
		})
		if asked.Load() != 1 || err == nil || err.Error() != "API error: not that" {
			t.Errorf("asked %d times, err = %v", asked.Load(), err)
		}
	})
	t.Run("a request too long is known for one", func(t *testing.T) {
		_, err := askStreamed(t, BackendResponses, func(w http.ResponseWriter, _ *http.Request) {
			sse(w, `response.failed|{"response":{"error":{"code":"context_length_exceeded","message":"This model's maximum context length is 1000 tokens"}}}`)
		})
		if !IsContextOverflow(err) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("a numbered one keeps its status", func(t *testing.T) {
		_, err := askStreamed(t, BackendChatCompletions, func(w http.ResponseWriter, _ *http.Request) {
			sse(w, `{"error":{"code":402,"message":"balance is empty"}}`)
		})
		var status *StatusError
		if !errors.As(err, &status) || status.Code != 402 || ProviderMessage(status.Body) != "balance is empty" {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("claude's overload is retried", func(t *testing.T) {
		if got := newStreamedError(errorIn([]byte(`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`))).status; !isRetryableError(got, nil) {
			t.Errorf("status = %d", got)
		}
	})
}

// Cancelling the turn ends a streamed request at once and says so.
func TestCancelDuringAStream(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		sse(w, chatEvents[0])
		cancel()
		<-r.Context().Done()
	}))
	defer server.Close()
	started := time.Now()
	_, err := NewClient(server.URL, "key", WithStreaming(true)).Chat(ctx, ChatRequest{Model: "m"})
	if !errors.Is(err, context.Canceled) || time.Since(started) > 5*time.Second {
		t.Errorf("after %s: err = %v", time.Since(started), err)
	}
}

// Several calls can come under one index, or none.
func TestStreamedCallsWithOddIndexes(t *testing.T) {
	for name, pieces := range map[string][]string{
		"one index": {
			`[{"index":0,"id":"a","function":{"name":"Read","arguments":"{\"n\":1}"}}]`,
			`[{"index":0,"id":"b","function":{"name":"Read","arguments":"{\"n\":2}"}}]`,
		},
		"no index": {
			`[{"id":"a","function":{"name":"Read","arguments":"{\"n\":"}}]`,
			`[{"function":{"arguments":"1}"}}]`,
			`[{"id":"b","function":{"name":"Read","arguments":"{\"n\":2}"}}]`,
		},
		"the id on every piece": {
			`[{"index":0,"id":"a","function":{"name":"Read","arguments":"{\"n\":"}}]`,
			`[{"index":0,"id":"a","function":{"name":"Read","arguments":"1}"}}]`,
			`[{"index":1,"id":"b","function":{"name":"Read","arguments":"{\"n\":2}"}}]`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := &chatStream{}
			for _, p := range pieces {
				if _, err := s.event("", []byte(`{"choices":[{"delta":{"tool_calls":`+p+`}}]}`)); err != nil {
					t.Fatal(err)
				}
			}
			var got []string
			for _, c := range s.calls {
				got = append(got, c.id+" "+c.name+" "+c.args.String())
			}
			if want := []string{`a Read {"n":1}`, `b Read {"n":2}`}; !reflect.DeepEqual(got, want) {
				t.Errorf("calls = %q, want %q", got, want)
			}
		})
	}
}

// A call whose arguments the output limit cut short must not run as if they
// were whole, nor break the reading of the reply.
func TestStreamedMessagesInputCutShort(t *testing.T) {
	resp, err := askStreamed(t, BackendMessages, func(w http.ResponseWriter, _ *http.Request) {
		sse(w,
			`content_block_start|{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"c","name":"Shell","input":{}}}`,
			`content_block_delta|{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"command\":\"rm -rf build"}}`,
			`message_delta|{"type":"message_delta","delta":{"stop_reason":"max_tokens"}}`,
			`message_stop|{"type":"message_stop"}`)
	})
	if err != nil {
		t.Fatal(err)
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(resp.Choices[0].Message.ToolCalls[0].Function.Arguments), &args); err != nil {
		t.Fatal(err)
	}
	if _, ok := args["command"]; ok || resp.Choices[0].FinishReason != "length" {
		t.Errorf("args = %v, finish = %q", args, resp.Choices[0].FinishReason)
	}
}

// Events are separated by blank lines, whatever the line ends, lengths and
// comments between them.
func TestReadEvents(t *testing.T) {
	long := strings.Repeat("y", 20_000)
	in := ": keep-alive\r\n\r\nevent: a\r\ndata: one\r\ndata: two\r\n\r\n\n\ndata:" + long + "\n\nevent: b\ndata: last"
	var got []string
	done, err := readEvents(strings.NewReader(in), func(name string, data []byte) (bool, error) {
		got = append(got, name+"="+string(data))
		return false, nil
	})
	if want := []string{"a=one\ntwo", "=" + long, "b=last"}; done || err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("done %v, err %v, %d events", done, err, len(got))
	}
}

// The connection a streamed reply came over serves the next request, so a
// turn does not pay for a new TLS handshake at every step.
func TestStreamedRepliesShareAConnection(t *testing.T) {
	var opened atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sse(w, chatEvents...)
		time.Sleep(20 * time.Millisecond) // the end of the body follows its last event
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			opened.Add(1)
		}
	}
	server.StartTLS()
	defer server.Close()
	client := NewClient(server.URL, "key", WithStreaming(true))
	client.client.Transport = server.Client().Transport
	for range 3 {
		if _, err := client.Chat(context.Background(), ChatRequest{Model: "m"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := opened.Load(); got != 1 {
		t.Errorf("three requests opened %d connections, want 1", got)
	}
}
