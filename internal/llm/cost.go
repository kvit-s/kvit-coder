package llm

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
)

// This file adds up what a turn's requests cost, from what the replies say.
//
// OpenCode reports a request's cost in the reply's own usage object, whichever
// protocol it is asked over, and for a stream in the event with the final
// token counts (https://opencode.ai/docs/console/api/inference/#cost):
//
//	"usage": {"prompt_tokens": 1200, "completion_tokens": 300,
//	          "cost": 0,
//	          "opencode": {"billing_source": "go", "list_cost": 0.00412,
//	                       "allowance": 0.00275}}
//
// cost is what was charged to the account's balance, zero for a request a Go
// subscription covers, and list_cost is the same request at the model's API
// price. Other providers give a cost of their own in other units or shapes, so
// nothing is read from a reply without the opencode object.
//
// The counting is done where a request is sent, and the meter travels in the
// context, so every request made on a turn's behalf is counted once, whichever
// client sends it: the loop's, a subagent's, a compaction's, a title's.

// TurnCost is what a turn's requests cost together. A field that is not known
// for every one of them is left out, and never holds the sum of some.
type TurnCost struct {
	// APIUSD is the price of the requests at the models' API rates, in US
	// dollars, whether or not anyone was charged it.
	APIUSD *float64 `json:"apiUsd,omitempty"`
	// ChargedUSD is what was charged for them, in US dollars.
	ChargedUSD *float64 `json:"chargedUsd,omitempty"`
	// BillingSource is what paid, in OpenCode's words: "free", "balance",
	// "go", "go-plus" or "byok", or MixedBilling.
	BillingSource string `json:"billingSource,omitempty"`
	// Allowance is how much of a Go plan's monthly allowance they used, in
	// dollars of the plan's monthly limit. It is not an API price: each model
	// has a monthly limit of its own, so a dollar of one model's usage can
	// take more of the allowance than a dollar of another's.
	Allowance *float64 `json:"allowance,omitempty"`
}

// MixedBilling is the BillingSource of requests that were not all paid for the
// same way.
const MixedBilling = "mixed"

// CostMeter adds up what the requests sent with it in their context cost
// (ContextWithCostMeter). Its methods may be called from any goroutine and on
// a nil meter.
type CostMeter struct {
	mu        sync.Mutex
	endpoints map[string]*meteredEndpoint
	list      dollarSum
	charged   dollarSum
	allowance dollarSum
	sources   map[string]bool // "" for a reply that named none
	held      int
	watcher   func()
}

// meteredEndpoint is what the meter knows of one base URL.
type meteredEndpoint struct {
	// reports is set once a reply of the endpoint gave its cost.
	reports bool
	// unpriced counts the requests whose cost is not known: those still under
	// way, those that ended without a complete reply, and those whose reply
	// did not give one.
	unpriced int
}

// dollarSum adds amounts and remembers whether one was missing.
type dollarSum struct {
	sum     float64
	missing bool
}

func (s *dollarSum) add(amount *float64) {
	if amount == nil {
		s.missing = true
		return
	}
	s.sum += *amount
}

func (s *dollarSum) total() *float64 {
	if s.missing {
		return nil
	}
	sum := s.sum
	return &sum
}

// NewCostMeter returns a meter that has counted nothing.
func NewCostMeter() *CostMeter {
	return &CostMeter{endpoints: map[string]*meteredEndpoint{}, sources: map[string]bool{}}
}

type costMeterKey struct{}

// ContextWithCostMeter returns a context whose requests m counts.
func ContextWithCostMeter(ctx context.Context, m *CostMeter) context.Context {
	return context.WithValue(ctx, costMeterKey{}, m)
}

// CostMeterFrom is the meter counting ctx's requests, nil for none.
func CostMeterFrom(ctx context.Context) *CostMeter {
	m, _ := ctx.Value(costMeterKey{}).(*CostMeter)
	return m
}

// Hold says that work which may send more requests has begun, until the
// returned function is called. See Final.
func (m *CostMeter) Hold() (release func()) {
	if m == nil {
		return func() {}
	}
	m.mu.Lock()
	m.held++
	m.mu.Unlock()
	return sync.OnceFunc(func() {
		m.mu.Lock()
		m.held--
		m.mu.Unlock()
	})
}

// Watch has fn called each time a request begins or ends, in place of the
// function given before; nil ends it. fn is called on the request's goroutine
// and may take a Snapshot.
func (m *CostMeter) Watch(fn func()) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.watcher = fn
	m.mu.Unlock()
}

func (m *CostMeter) changed() {
	m.mu.Lock()
	fn := m.watcher
	m.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// Snapshot is what the requests so far cost together, nil when no reply has
// said what it cost. While a request is under way, and once one's cost could
// not be learned, the amounts are left out.
func (m *CostMeter) Snapshot() *TurnCost { return m.snapshot(false) }

// Final is Snapshot at the turn's end. With work still going that may send
// more requests (Hold), such as a subagent nobody waited for, the amounts are
// left out, because they would leave those requests out.
func (m *CostMeter) Final() *TurnCost { return m.snapshot(true) }

func (m *CostMeter) snapshot(final bool) *TurnCost {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	reported, complete := false, !final || m.held == 0
	for base, e := range m.endpoints {
		reported = reported || e.reports
		// A server on the person's own network that has never given a cost
		// is a model they run themselves. It has no API price, so its
		// requests are not missing from the sum. config.yaml's example has
		// one write the titles of sessions that otherwise run on OpenCode.
		if e.unpriced > 0 && (e.reports || !onOwnNetwork(base)) {
			complete = false
		}
	}
	if !reported {
		return nil
	}
	out := &TurnCost{}
	named := len(m.sources)
	if m.sources[""] {
		named--
	}
	if named > 1 {
		out.BillingSource = MixedBilling
	}
	if !complete {
		return out
	}
	out.APIUSD = m.list.total()
	out.ChargedUSD = m.charged.total()
	if named == 1 && len(m.sources) == 1 {
		for source := range m.sources {
			out.BillingSource = source
		}
		out.Allowance = m.allowance.total()
	}
	return out
}

// begin counts a request to the endpoint at base as under way. settle ends it:
// with the reply, with nil where the endpoint was asked but gave no complete
// reply, or, with sent false, as a request nothing can have been charged for.
func (m *CostMeter) begin(base string) (settle func(sent bool, reply []byte)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.endpoints[base]
	if e == nil {
		e = &meteredEndpoint{}
		m.endpoints[base] = e
	}
	e.unpriced++
	return func(sent bool, reply []byte) {
		var cost *requestCost
		if sent {
			cost = reportedCost(reply)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if sent && cost == nil {
			return
		}
		e.unpriced--
		if cost == nil {
			return
		}
		e.reports = true
		m.list.add(cost.list)
		m.charged.add(cost.charged)
		m.allowance.add(cost.allowance)
		m.sources[cost.source] = true
	}
}

// requestCost is what one reply says its request cost. An amount it did not
// give, or gave as something other than a number, is nil.
type requestCost struct {
	list, charged, allowance *float64
	source                   string
}

// reportedCost reads OpenCode's account of a request from its reply, nil when
// the reply has none.
func reportedCost(reply []byte) *requestCost {
	var r struct {
		Usage struct {
			Cost     json.RawMessage `json:"cost"`
			OpenCode *struct {
				ListCost      json.RawMessage `json:"list_cost"`
				BillingSource json.RawMessage `json:"billing_source"`
				Allowance     json.RawMessage `json:"allowance"`
				Estimated     json.RawMessage `json:"estimated"`
			} `json:"opencode"`
		} `json:"usage"`
	}
	if json.Unmarshal(reply, &r) != nil || r.Usage.OpenCode == nil {
		return nil
	}
	oc := r.Usage.OpenCode
	c := &requestCost{list: dollars(oc.ListCost), charged: dollars(r.Usage.Cost), allowance: dollars(oc.Allowance)}
	_ = json.Unmarshal(oc.BillingSource, &c.source)
	// With the person's own provider key, cost can be OpenCode's estimate of
	// what that provider will charge, which is not an amount charged.
	var estimated bool
	if json.Unmarshal(oc.Estimated, &estimated) == nil && estimated {
		c.charged = nil
	}
	return c
}

// dollars reads an amount, nil for a missing one, null, or anything else.
func dollars(raw json.RawMessage) *float64 {
	var amount *float64
	if json.Unmarshal(raw, &amount) != nil || amount == nil || *amount < 0 {
		return nil
	}
	return amount
}

// onOwnNetwork reports whether base names a server on this machine or on the
// private network it is in.
func onOwnNetwork(base string) bool {
	u, err := url.Parse(base)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
	}
	// A name without a dot is one only the local network resolves.
	return host != "" && (!strings.Contains(host, ".") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".localhost"))
}

// exchangeCounted is exchange, with the attempt counted by the meter in the
// request's context.
//
// An answer with an error status is taken as not charged. One that began and
// did not finish, or a request given up on before any answer came, may have
// been: the model may have run. Its cost is then not known, and neither is the
// turn's.
func (c *Client) exchangeCounted(req *http.Request, reply func() streamedReply) (*answer, error) {
	meter := CostMeterFrom(req.Context())
	if meter == nil {
		return c.exchange(req, reply)
	}
	var connected atomic.Bool
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	}))
	settle := meter.begin(c.baseURL)
	meter.changed()
	defer meter.changed()
	out, err := c.exchange(req, reply)
	switch {
	case err != nil:
		settle(connected.Load(), nil)
	case out.status != http.StatusOK:
		settle(out.began, nil)
	default:
		settle(true, out.body)
	}
	return out, err
}
