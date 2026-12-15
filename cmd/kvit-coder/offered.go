package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/kvit-s/kvit-coder/internal/config"
	"github.com/kvit-s/kvit-coder/internal/modelsetup"
)

// Besides the model rows of the configuration, kvit-coder offers the chat
// models each hosted provider with a saved or set key serves (modelsetup.Offers):
// `kvit-coder acp` lists them in its model setting, and choosing one there, or
// naming its id with -m, saves its row to models.yaml as :setup would. What
// they are is read from the copies of the providers' model lists and of the
// models.dev catalog in ~/.kvit-coder/cache, so listing them waits on no
// network; refresh fetches the copies that are a day old or missing.

// offerSources is what the offers are worked out from: the hosted providers
// with and without a key, the cached model lists of those with one, the
// cached catalog, and which of these are out of date or missing.
type offerSources struct {
	dir     string
	keyed   []modelsetup.Provider
	keyless []modelsetup.Provider
	lists   map[string][]modelsetup.ListedModel
	catalog *modelsetup.Catalog

	staleCatalog bool
	staleLists   []modelsetup.Provider
	// force has refresh fetch the catalog however young the copy on disk is,
	// for `kvit-coder models --refresh`.
	force bool
}

// readOfferSources reads the caches. Nothing is fetched, and nothing is read
// for a provider without a key.
func readOfferSources(now time.Time) offerSources {
	src := offerSources{lists: map[string][]modelsetup.ListedModel{}}
	if dir, err := modelsetup.CacheDir(); err == nil {
		src.dir = dir
	}
	for _, p := range modelsetup.Providers {
		if p.Kind != modelsetup.Hosted {
			continue
		}
		if config.LookupKey(p.KeyEnv) == "" {
			src.keyless = append(src.keyless, p)
			continue
		}
		src.keyed = append(src.keyed, p)
		if src.dir == "" {
			continue
		}
		list, fresh := modelsetup.CachedList(src.dir, p, now)
		src.lists[p.Key] = list
		if !fresh {
			src.staleLists = append(src.staleLists, p)
		}
	}
	if len(src.keyed) > 0 && src.dir != "" {
		var fresh bool
		src.catalog, fresh = modelsetup.CachedCatalog(src.dir, now)
		src.staleCatalog = !fresh
	}
	return src
}

// stale reports whether anything the offers come from is out of date or
// missing.
func (src offerSources) stale() bool {
	return src.dir != "" && (src.staleCatalog || len(src.staleLists) > 0)
}

// offers are the models the providers with a key serve and cfg has no row
// for.
func (src offerSources) offers(cfg *config.Config) []modelsetup.ProviderOffers {
	return modelsetup.Offers(src.keyed, src.lists, src.catalog, cfg.ModelList())
}

// find is the offer whose row id is ref, compared without regard to case as
// row ids are.
func (src offerSources) find(cfg *config.Config, ref string) (modelsetup.Offer, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return modelsetup.Offer{}, false
	}
	for _, g := range src.offers(cfg) {
		for _, o := range g.Offers {
			if strings.EqualFold(o.Row.ID, ref) {
				return o, true
			}
		}
	}
	return modelsetup.Offer{}, false
}

// refresh fetches what is out of date or missing and saves it in the cache
// directory, the catalog and each list at the same time. A fetch that fails
// is said on log and leaves the copy on disk as it was; the failures of the
// lists are also returned, by the provider's key.
func (src offerSources) refresh(ctx context.Context, cfg *config.Config, log io.Writer) map[string]error {
	failed := map[string]error{}
	if src.dir == "" {
		return failed
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	say := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintf(log, format+"\n", args...)
	}
	if src.staleCatalog {
		wg.Add(1)
		go func() {
			defer wg.Done()
			load := modelsetup.LoadCatalog
			if src.force {
				load = modelsetup.RefreshCatalog
			}
			_, warn, err := load(ctx, nil, src.dir, time.Now())
			switch {
			case err != nil:
				say("kvit-coder: the models.dev catalog could not be fetched: %v", err)
			case warn != "":
				say("kvit-coder: %s", warn)
			}
		}()
	}
	for _, p := range src.staleLists {
		wg.Add(1)
		go func(p modelsetup.Provider) {
			defer wg.Done()
			headers := cfg.HeadersFor(config.ModelEntry{Headers: p.Headers})
			var err error
			if key := config.LookupKey(p.KeyEnv); key != "" {
				_, err = modelsetup.RefreshList(ctx, nil, src.dir, p, key, headers, time.Now())
			} else {
				_, err = modelsetup.RefreshListWithoutKey(ctx, nil, src.dir, p, headers, time.Now())
			}
			if err != nil {
				say("kvit-coder: %s did not list its models: %v", p.Name, err)
				mu.Lock()
				failed[p.Key] = err
				mu.Unlock()
			}
		}(p)
	}
	wg.Wait()
	return failed
}

// findOffer finds the offer whose id is ref. When the cached lists have none
// and a list or the catalog is out of date or missing, they are fetched first
// and looked at again, so an id copied from another machine resolves on one
// whose cache is empty. This waits on the network, and is for a choice
// somebody made: a turn's -m, `auth -m`, a client's session/set_config_option.
func findOffer(ctx context.Context, cfg *config.Config, ref string, log io.Writer) (modelsetup.Offer, bool) {
	src := readOfferSources(time.Now())
	if o, ok := src.find(cfg, ref); ok || !src.stale() {
		return o, ok
	}
	src.refresh(ctx, cfg, log)
	return readOfferSources(time.Now()).find(cfg, ref)
}

// addOffer saves the row of an offer to models.yaml, as :setup saves a model
// ticked there, and puts it in cfg. A model models.dev does not describe is
// sent a test request first, as :setup suggests for one: the request finds
// the protocol the model is served over, and a model that does not answer is
// refused with the reason.
func addOffer(ctx context.Context, cfg *config.Config, o modelsetup.Offer) (config.ModelEntry, error) {
	row := o.Row
	if !o.Candidate.Described() {
		headers := cfg.HeadersFor(config.ModelEntry{Headers: o.Provider.Headers})
		res := modelsetup.Probe(ctx, o.Provider, row, config.LookupKey(o.Provider.KeyEnv), headers, true)
		if !res.OK() {
			return config.ModelEntry{}, fmt.Errorf("%s did not answer a test request, so it was not added: %v", row.Name, res.Err)
		}
		if res.Backend != row.APIBackend {
			modelsetup.SetBackend(o.Provider, &row, res.Backend)
		}
	}
	if _, err := config.AppendSavedModelOnce(row); err != nil {
		return config.ModelEntry{}, fmt.Errorf("%s could not be saved: %v", row.Name, err)
	}
	cfg.AddSavedModel(row)
	return row, nil
}

// offeredModel is what -m does with a value no row of cfg has: the row of the
// offer with that id, added to models.yaml and to cfg. ok is false when no
// provider offers the id.
func offeredModel(ctx context.Context, cfg *config.Config, ref string, log io.Writer) (entry config.ModelEntry, ok bool, err error) {
	o, ok := findOffer(ctx, cfg, ref, log)
	if !ok {
		return config.ModelEntry{}, false, nil
	}
	entry, err = addOffer(ctx, cfg, o)
	return entry, true, err
}
