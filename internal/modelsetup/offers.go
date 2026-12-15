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
			if c.Unsupported != "" || (c.Catalog != nil && strings.EqualFold(c.Catalog.Status, "deprecated")) {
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
	for _, e := range rows {
		if e.Model != model {
			continue
		}
		base := strings.TrimRight(strings.TrimSpace(e.BaseURL), "/")
		if strings.EqualFold(base, p.BaseURL) || (p.MessagesURL != "" && strings.EqualFold(base, p.MessagesURL)) {
			return true
		}
	}
	return false
}
