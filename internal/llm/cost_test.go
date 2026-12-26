package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// openCodeBase is a public address, which these tests answer from a server of
// their own: hostedClient sends every connection there, whatever its host.
const openCodeBase = "http://opencode.example/zen/go/v1"

func hostedClient(t *testing.T, base string, handler http.HandlerFunc, opts ...Option) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	c := NewClient(base, "key", append([]Option{WithMaxRetries(0)}, opts...)...)
	c.client.Transport = &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
		},
	}
	return c
}

// chatCosting is a whole chat-completions reply whose usage has more after the
// token counts.
func chatCosting(more string) string {
	return `{"id":"c1","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":50,"completion_tokens":20,"total_tokens":70` + more + `}}`
}

// costUsage is what OpenCode adds to a reply's usage.
func costUsage(source string, list, charged, allowance float64) string {
	more := fmt.Sprintf(`,"cost":%g,"opencode":{"billing_source":%q,"list_cost":%g`, charged, source, list)
	if allowance >= 0 {
		more += fmt.Sprintf(`,"allowance":%g`, allowance)
	}
	return more + `,"tokens":{"input":50,"output":20}}`
}

func ask(ctx context.Context, c *Client) error {
	_, err := c.Chat(ctx, ChatRequest{Model: "m", Messages: []Message{{Role: RoleUser, Content: "hi"}}})
	return err
}

func dollarsText(v *float64) string {
	if v == nil {
		return "-"
	}
	return fmt.Sprintf("%g", math.Round(*v*1e9)/1e9)
}

// said is a snapshot as "api charged source allowance", "-" for a field left
// out and "none" for no snapshot.
func said(c *TurnCost) string {
	if c == nil {
		return "none"
	}
	source := c.BillingSource
	if source == "" {
		source = "-"
	}
	return strings.Join([]string{dollarsText(c.APIUSD), dollarsText(c.ChargedUSD), source, dollarsText(c.Allowance)}, " ")
}

func wantCost(t *testing.T, m *CostMeter, want string) {
	t.Helper()
	if got := said(m.Snapshot()); got != want {
		t.Errorf("the turn cost %q, want %q", got, want)
	}
}

// Each protocol's reply gives its cost, asked for whole and as a stream, where
// OpenCode documents it: the last usage chunk, response.completed and
// message_delta.
func TestCostIsReadFromEveryKindOfReply(t *testing.T) {
	const cost = `"cost":0.001,"opencode":{"billing_source":"go","list_cost":0.25,"allowance":0.125}`
	withCost := func(s string) string {
		out := strings.Replace(s, `"output_tokens":20`, `"output_tokens":20,`+cost, 1)
		return strings.Replace(out, `"completion_tokens":20`, `"completion_tokens":20,`+cost, 1)
	}
	events := func(list []string) []string {
		out := make([]string, len(list))
		for i, e := range list {
			out[i] = withCost(e)
		}
		return out
	}
	noOutput := `{"id":"resp_1","model":"m","status":"completed","output":[],"usage":{"input_tokens":50,"output_tokens":20}}`
	for _, tc := range []struct {
		name, backend, whole string
		events               []string
	}{
		{"chat completions", BackendChatCompletions, chatWhole, chatEvents},
		{"responses", BackendResponses, responsesWhole,
			[]string{`response.completed|{"type":"response.completed","response":` + responsesWhole + `}`}},
		{"responses with an empty last event", BackendResponses, responsesWhole, []string{
			`response.output_item.done|{"type":"response.output_item.done","item":{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"Hi."}]}}`,
			`response.completed|{"type":"response.completed","response":` + noOutput + `}`}},
		{"messages", BackendMessages, messagesWhole, messagesEvents},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, stream %v", tc.name, stream), func(t *testing.T) {
				c := hostedClient(t, openCodeBase, func(w http.ResponseWriter, _ *http.Request) {
					if stream {
						sse(w, events(tc.events)...)
						return
					}
					_, _ = io.WriteString(w, withCost(tc.whole))
				}, WithBackend(tc.backend), WithStreaming(stream))
				m := NewCostMeter()
				if err := ask(ContextWithCostMeter(context.Background(), m), c); err != nil {
					t.Fatal(err)
				}
				wantCost(t, m, "0.25 0.001 go 0.125")
			})
		}
	}
}

// A turn's amounts are the sums over its requests, each left out as soon as one
// request did not give it.
func TestTurnCostSums(t *testing.T) {
	goPaid := func(list, allowance float64) string { return costUsage("go", list, 0, allowance) }
	for _, tc := range []struct {
		name    string
		replies []string // what each reply's usage has after its token counts
		want    string
	}{
		{"a plan's requests", []string{goPaid(0.5, 0.25), goPaid(0.25, 0.125)}, "0.75 0 go 0.375"},
		{"the balance", []string{costUsage("balance", 0.5, 0.5, -1), costUsage("balance", 0.25, 0.25, -1)}, "0.75 0.75 balance -"},
		{"a plan that ran out", []string{goPaid(0.5, 0.25), costUsage("balance", 0.25, 0.25, -1)}, "0.75 0.25 mixed -"},
		{"different sources, each with an allowance", []string{goPaid(0.5, 0.25), costUsage("go-plus", 0.25, 0, 0.125)}, "0.75 0 mixed -"},
		{"a free model", []string{costUsage("free", 0, 0, -1)}, "0 0 free -"},
		{"one reply without a price", []string{goPaid(0.5, 0.25), ""}, "- - - -"},
		{"different sources and one reply without a price", []string{goPaid(0.5, 0.25), costUsage("balance", 1, 1, -1), ""}, "- - mixed -"},
		{"a zero charge does not stand in for a missing list price",
			[]string{goPaid(0.5, 0.25), `,"cost":0,"opencode":{"billing_source":"go","allowance":0.5}`}, "- 0 go 0.75"},
		{"a charge missing", []string{goPaid(0.5, 0.25), `,"opencode":{"billing_source":"go","list_cost":1,"allowance":0.5}`}, "1.5 - go 0.75"},
		{"an allowance missing", []string{goPaid(0.5, 0.25), costUsage("go", 0.5, 0, -1)}, "1 0 go -"},
		{"a source missing", []string{goPaid(0.5, 0.25), `,"cost":0,"opencode":{"list_cost":1,"allowance":0.5}`}, "1.5 0 - -"},
		{"an estimate is not a charge", []string{`,"cost":0.5,"opencode":{"billing_source":"byok","list_cost":0.5,"estimated":true}`}, "0.5 - byok -"},
		{"a provider's own charge", []string{`,"cost":0.4,"opencode":{"billing_source":"byok","list_cost":0.5}`}, "0.5 0.4 byok -"},
		{"amounts that are not amounts", []string{`,"cost":"0.5","opencode":{"billing_source":7,"list_cost":null,"allowance":-1}`}, "- - - -"},

		// Other providers' own costs are in other units and shapes. Nothing
		// is read from them, and the reply is read as before.
		{"OpenRouter's cost", []string{`,"cost":0.5,"is_byok":false,"cost_details":{"upstream_inference_cost":null}`}, "none"},
		{"a cost that is an object", []string{`,"cost":{"total_cost":0.5}`}, "none"},
		{"no cost at all", []string{""}, "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := 0
			c := hostedClient(t, openCodeBase, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, chatCosting(tc.replies[next]))
				next++
			})
			m := NewCostMeter()
			for range tc.replies {
				if err := ask(ContextWithCostMeter(context.Background(), m), c); err != nil {
					t.Fatal(err)
				}
			}
			wantCost(t, m, tc.want)
		})
	}
}

// A request that failed before the model could run costs nothing, and the retry
// that worked is counted once. One whose reply began and broke off may have
// been charged, so the total is not known.
func TestCostOfRequestsThatFailed(t *testing.T) {
	good := chatCosting(costUsage("go", 0.5, 0, 0.25))
	for _, tc := range []struct {
		name  string
		first http.HandlerFunc
		want  string
	}{
		{"refused with a status", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"message":"busy"}}`)
		}, "0.5 0 go 0.25"},
		{"cut off in the middle", func(w http.ResponseWriter, _ *http.Request) { sse(w, chatEvents[:5]...) }, "- - - -"},
		{"an error in the middle", func(w http.ResponseWriter, _ *http.Request) {
			sse(w, chatEvents[0], chatEvents[1], `{"error":{"code":502,"message":"upstream failed"}}`)
		}, "- - - -"},
		{"no answer", func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
		}, "- - - -"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			asked := 0
			c := hostedClient(t, openCodeBase, func(w http.ResponseWriter, r *http.Request) {
				if asked++; asked == 1 {
					tc.first(w, r)
					return
				}
				_, _ = io.WriteString(w, good)
			}, WithStreaming(true), WithMaxRetries(1))
			m := NewCostMeter()
			if err := ask(ContextWithCostMeter(context.Background(), m), c); err != nil {
				t.Fatal(err)
			}
			if asked != 2 {
				t.Fatalf("asked %d times, want a retry", asked)
			}
			wantCost(t, m, tc.want)
		})
	}

	t.Run("not connected", func(t *testing.T) {
		t.Parallel()
		c := hostedClient(t, openCodeBase, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, good) }, WithMaxRetries(1))
		transport := c.client.Transport.(*http.Transport)
		dial, dialed := transport.DialContext, 0
		transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if dialed++; dialed == 1 {
				return nil, errors.New("no route")
			}
			return dial(ctx, network, addr)
		}
		m := NewCostMeter()
		if err := ask(ContextWithCostMeter(context.Background(), m), c); err != nil {
			t.Fatal(err)
		}
		wantCost(t, m, "0.5 0 go 0.25")
	})
}

// While a request is under way its cost is not known, so neither is the sum;
// afterwards it is, and one given up on leaves the sum unknown for good.
func TestCostWhileARequestIsUnderWay(t *testing.T) {
	entered, answer := make(chan struct{}), make(chan struct{})
	first := true
	c := hostedClient(t, openCodeBase, func(w http.ResponseWriter, r *http.Request) {
		if !first {
			_, _ = io.Copy(io.Discard, r.Body)
			entered <- struct{}{}
			select {
			case <-answer:
			case <-r.Context().Done():
				return
			}
		}
		first = false
		_, _ = io.WriteString(w, chatCosting(costUsage("go", 0.5, 0, 0.25)))
	})
	m := NewCostMeter()
	ctx, cancel := context.WithCancel(ContextWithCostMeter(context.Background(), m))
	defer cancel()
	if err := ask(ctx, c); err != nil {
		t.Fatal(err)
	}
	wantCost(t, m, "0.5 0 go 0.25")

	done := make(chan error, 1)
	go func() { done <- ask(ctx, c) }()
	<-entered
	wantCost(t, m, "- - - -")
	answer <- struct{}{}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	wantCost(t, m, "1 0 go 0.5")

	go func() { done <- ask(ctx, c) }()
	<-entered
	cancel()
	if err := <-done; err == nil {
		t.Fatal("a cancelled request succeeded")
	}
	wantCost(t, m, "- - - -")
}

// A model on the person's own network has no API price, so its requests do not
// leave the sum unknown. A hosted model that gives no price does, and so does a
// local server that has given one, since it passes requests on.
func TestCostBesideOtherEndpoints(t *testing.T) {
	priced := chatCosting(costUsage("go", 0.5, 0, 0.25))
	for _, tc := range []struct {
		name, base string
		replies    []string
		want       string
	}{
		{"this machine", "http://127.0.0.1:8080/v1", []string{chatCosting("")}, "0.5 0 go 0.25"},
		{"the private network", "http://192.168.1.20:8090/v1", []string{chatCosting("")}, "0.5 0 go 0.25"},
		{"a name on it", "http://workstation:8090/v1", []string{chatCosting("")}, "0.5 0 go 0.25"},
		{"another provider", "https://api.example.com/v1", []string{chatCosting("")}, "- - - -"},
		{"a local gateway", "http://127.0.0.1:4000/v1", []string{priced, chatCosting("")}, "- - - -"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			main := hostedClient(t, openCodeBase, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, priced) })
			next := 0
			other := hostedClient(t, strings.Replace(tc.base, "https:", "http:", 1), func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, tc.replies[next])
				next++
			})
			m := NewCostMeter()
			ctx := ContextWithCostMeter(context.Background(), m)
			for range tc.replies {
				if err := ask(ctx, other); err != nil {
					t.Fatal(err)
				}
			}
			if err := ask(ctx, main); err != nil {
				t.Fatal(err)
			}
			wantCost(t, m, tc.want)
		})
	}
}

// At the turn's end, work that may still send requests leaves the total
// unknown; before a question it does not, as nothing of it is under way.
func TestFinalCostWaitsForHeldWork(t *testing.T) {
	c := hostedClient(t, openCodeBase, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, chatCosting(costUsage("go", 0.5, 0, 0.25)))
	})
	m := NewCostMeter()
	if err := ask(ContextWithCostMeter(context.Background(), m), c); err != nil {
		t.Fatal(err)
	}
	release := m.Hold()
	wantCost(t, m, "0.5 0 go 0.25")
	if got := said(m.Final()); got != "- - - -" {
		t.Errorf("with work going, the final cost is %q", got)
	}
	release()
	release()
	if got := said(m.Final()); got != "0.5 0 go 0.25" {
		t.Errorf("the final cost is %q", got)
	}
}

// Without a meter nothing is counted, and a nil one answers as an empty one.
func TestNoCostMeter(t *testing.T) {
	c := hostedClient(t, openCodeBase, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, chatCosting(costUsage("go", 0.5, 0, 0.25)))
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := ask(ctx, c); err != nil {
		t.Fatal(err)
	}
	var m *CostMeter
	m.Hold()()
	if m.Snapshot() != nil || m.Final() != nil {
		t.Error("a nil meter has a cost")
	}
}
