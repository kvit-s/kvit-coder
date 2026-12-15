package modelsetup

import (
	"strings"

	"github.com/kvit-s/kvit-coder/internal/config"
)

// An offer is a model a hosted provider serves that the configuration has no
// row for yet. `kvit-coder acp` lists the offers beside the rows, so a client
// can pick a model nobody has ticked in :setup, and adds the row when one is
// picked; -m on the command line takes an offer's id the same way.

// Offer is one such model, with the row :setup would save for it.
type Offer struct {
	Provider  Provider
	Candidate Candidate
	Row       config.ModelEntry
}

// ProviderOffers is one provider's offers, in the order of its model list.
type ProviderOffers struct {
	Provider Provider
	Offers   []Offer
}

// Offers works out, for each provider given, the models in its list (lists
// is keyed by Provider.Key) that :setup would let a person tick and that are
// worth offering: models that chat, over a protocol kvit-coder speaks, not
// marked deprecated on models.dev, and not already sent to that provider by
// one of rows. Each offer has the row Row builds for it, with an id that no
// row and no earlier offer has, so the same lists, catalog and rows always
// give the same ids. A provider with nothing to offer is left out.
func Offers(providers []Provider, lists map[string][]ListedModel, cat *Catalog, rows []config.ModelEntry) []ProviderOffers {
	taken := map[string]bool{}
	for _, e := range rows {
		taken[strings.ToLower(e.ID)] = true
	}
	isTaken := func(id string) bool { return taken[strings.ToLower(id)] }
	var out []ProviderOffers
	for _, p := range providers {
		var chat []ListedModel
		for _, m := range lists[p.Key] {
			if m.Chats() && !HasRow(p, m.ID, rows) {
				chat = append(chat, m)
			}
		}
		group := ProviderOffers{Provider: p}
		for _, c := range Candidates(p, chat, cat) {
			if c.Unsupported != "" || c.Catalog.Deprecated() {
				continue
			}
			row := Row(p, c, isTaken)
			taken[strings.ToLower(row.ID)] = true
			group.Offers = append(group.Offers, Offer{Provider: p, Candidate: c, Row: row})
		}
		if len(group.Offers) > 0 {
			out = append(out, group)
		}
	}
	return out
}

// HasRow reports whether one of rows already sends model to provider p: the
// same model id at the provider's address, or at its address for Claude's
// messages protocol.
func HasRow(p Provider, model string, rows []config.ModelEntry) bool {
	return rowIndex(p, model, rows) >= 0
}

// rowIndex is the first of rows that sends model to provider p, -1 for none.
func rowIndex(p Provider, model string, rows []config.ModelEntry) int {
	for i, e := range rows {
		if e.Model != model {
			continue
		}
		base := strings.TrimRight(strings.TrimSpace(e.BaseURL), "/")
		if strings.EqualFold(base, p.BaseURL) || (p.MessagesURL != "" && strings.EqualFold(base, p.MessagesURL)) {
			return i
		}
	}
	return -1
}

// Served is one chat model in a hosted provider's list, as `kvit-coder
// models` prints it: one of the configuration's rows, or a model that is not
// a row yet, with the row it would get.
type Served struct {
	Candidate Candidate
	// Row is the configuration's own row when RowIndex is 0 or more, its
	// position among the rows; the first when several send this model to this
	// provider. Otherwise it is the row Offers gives the model, or would give
	// it when Unusable is set.
	Row      config.ModelEntry
	RowIndex int
	// Unusable says why Offers leaves the model out: a protocol kvit-coder
	// does not speak, or deprecated on models.dev. Empty for a row and for an
	// offer.
	Unusable string
}

// ProviderServed is one provider's chat models, in the order of its list.
type ProviderServed struct {
	Provider Provider
	Models   []Served
}

// ServedModels is every chat model in the lists of the providers given, rows
// included; the arguments are those of Offers, which decides what can be
// used and which id a new row gets, so an id here is the one `kvit-coder acp`
// offers and -m takes. Every provider is in the answer, in the order given.
func ServedModels(providers []Provider, lists map[string][]ListedModel, cat *Catalog, rows []config.ModelEntry) []ProviderServed {
	offered := map[string]map[string]config.ModelEntry{}
	for _, g := range Offers(providers, lists, cat, rows) {
		byModel := map[string]config.ModelEntry{}
		for _, o := range g.Offers {
			byModel[o.Candidate.ID] = o.Row
		}
		offered[g.Provider.Key] = byModel
	}
	out := make([]ProviderServed, 0, len(providers))
	for _, p := range providers {
		group := ProviderServed{Provider: p}
		for _, c := range Candidates(p, lists[p.Key], cat) {
			if !c.Listed.Chats() {
				continue
			}
			m := Served{Candidate: c, RowIndex: rowIndex(p, c.ID, rows)}
			if m.RowIndex >= 0 {
				m.Row = rows[m.RowIndex]
			} else if row, ok := offered[p.Key][c.ID]; ok {
				m.Row = row
			} else {
				m.Row = Row(p, c, nil)
				m.Unusable = "deprecated on models.dev"
				if c.Unsupported != "" {
					m.Unusable = "uses " + c.Unsupported
				}
			}
			group.Models = append(group.Models, m)
		}
		out = append(out, group)
	}
	return out
}
