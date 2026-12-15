package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/kvit-s/kvit-coder/internal/config"
	"github.com/kvit-s/kvit-coder/internal/modelsetup"
)

// `kvit-coder models` lists every chat model the hosted providers serve,
// whether or not the provider has a key and whether or not the model is a row
// of the configuration. `kvit-coder acp` offers only what can be chosen now;
// this is for a program, or a person, choosing what to add or to sign in to.

// modelsUsage is the text for `kvit-coder models --help` and a mistyped
// models command.
func modelsUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: kvit-coder models [--json] [--refresh] [-config <path>]")
	fmt.Fprintln(w)
	fmt.Fprintf(w, "Lists the chat models each hosted provider serves: %s.\n", hostedProviderList())
	fmt.Fprintln(w, "A provider without a key is listed too. No turn runs and no session is made.")
	fmt.Fprintln(w, "The lists are kept in ~/.kvit-coder/cache for a day and fetched again after that.")
}

// modelsReport is what `kvit-coder models --json` prints. docs/cli.md
// documents it for the programs that read it.
type modelsReport struct {
	Providers []modelsProvider `json:"providers"`
}

type modelsProvider struct {
	Name string `json:"name"`
	// Key is what `kvit-coder auth login --provider` takes.
	Key    string `json:"key"`
	KeyEnv string `json:"keyEnv"`
	HasKey bool   `json:"hasKey"`
	// Error says why the provider's list could not be fetched. Models is then
	// an older copy, or what models.dev lists for the provider.
	Error  string        `json:"error,omitempty"`
	Models []modelsModel `json:"models"`
	// Unusable are the models kvit-coder cannot be put on, kept out of Models
	// so that everything there can be chosen.
	Unusable []modelsUnusable `json:"unusable,omitempty"`

	served []modelsetup.Served
}

type modelsModel struct {
	// ID is the row's id, or the one the row would get: what -m and the ACP
	// model setting take.
	ID string `json:"id"`
	// Model is the provider's own id for the model.
	Model string `json:"model"`
	Name  string `json:"name"`
	Row   bool   `json:"row"`
	// Efforts and DefaultEffort are as in acpChoiceMeta, absent for a model
	// without effort levels.
	Efforts       []acpConfigValue `json:"efforts,omitempty"`
	DefaultEffort string           `json:"defaultEffort,omitempty"`
}

type modelsUnusable struct {
	Model  string `json:"model"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// runModels implements "kvit-coder models". Like acp and auth it is
// intercepted before flag.Parse.
func runModels(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("models", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "path to config file (default: the first of $KVIT_CODER_CONFIG, ./config.yaml, ~/.kvit-coder/config.yaml, config.yaml beside the binary)")
	asJSON := fs.Bool("json", false, "print one JSON object (its fields are in docs/cli.md)")
	refresh := fs.Bool("refresh", false, "fetch the lists again even when the copies are less than a day old")
	fs.Usage = func() {
		modelsUsage(stderr)
		fmt.Fprintln(stderr)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "kvit-coder models: unexpected argument %q\n\n", fs.Arg(0))
		fs.Usage()
		return 2
	}

	cfg, err := modelsConfig(*configPath, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "kvit-coder models: %v\n", err)
		return 1
	}
	report, err := listModels(context.Background(), cfg, *refresh, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "kvit-coder models: %v\n", err)
		return 1
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		err = enc.Encode(report)
	} else {
		err = report.print(stdout)
	}
	if err != nil {
		fmt.Fprintf(stderr, "kvit-coder models: %v\n", err)
		return 1
	}
	return 0
}

// modelsConfig is the configuration whose rows the list marks: the one a turn
// would use, or the rows of models.yaml alone when there is none yet, as on a
// new install.
func modelsConfig(configPath string, stderr io.Writer) (*config.Config, error) {
	path, note, err := config.ResolveNamed(configPath, config.DefaultConfigName)
	if note != "" {
		fmt.Fprintln(stderr, note)
	}
	if err != nil {
		rows, err := config.ReadSavedModels()
		if err != nil {
			return nil, fmt.Errorf("the saved models could not be read: %v", err)
		}
		return &config.Config{Models: rows}, nil
	}
	cfg, err := config.Load(path)
	if err != nil {
		return nil, fmt.Errorf("the configuration could not be loaded: %v", err)
	}
	return cfg, nil
}

// readModelSources is readOfferSources with the providers without a key read
// as well, each from its list as last fetched without one.
func readModelSources(now time.Time) offerSources {
	src := readOfferSources(now)
	if src.dir == "" {
		return src
	}
	for _, p := range src.keyless {
		list, fresh := modelsetup.CachedListWithoutKey(src.dir, p, now)
		src.lists[p.Key] = list
		if !fresh {
			src.staleLists = append(src.staleLists, p)
		}
	}
	if len(src.keyed) == 0 {
		var fresh bool
		src.catalog, fresh = modelsetup.CachedCatalog(src.dir, now)
		src.staleCatalog = !fresh
	}
	return src
}

// listModels works out the report. The copies in the cache are used as they
// are when they are fresh, and fetched first when they are a day old or
// missing, or when refresh is set. What could not be fetched is said on log,
// and the error is for when that leaves no provider with a model to list.
func listModels(ctx context.Context, cfg *config.Config, refresh bool, log io.Writer) (modelsReport, error) {
	if _, err := modelsetup.CacheDir(); err != nil {
		return modelsReport{}, err
	}
	var hosted []modelsetup.Provider
	for _, p := range modelsetup.Providers {
		if p.Kind == modelsetup.Hosted {
			hosted = append(hosted, p)
		}
	}

	src := readModelSources(time.Now())
	var failed map[string]error
	if refresh {
		src.force, src.staleCatalog, src.staleLists = true, true, hosted
	}
	if src.stale() {
		failed = src.refresh(ctx, cfg, log)
		src = readModelSources(time.Now())
	}
	// A list that is neither on disk nor to be had is made up from the
	// catalog. An empty list just fetched is the provider's answer, and stays.
	for _, p := range src.staleLists {
		if len(src.lists[p.Key]) == 0 {
			src.lists[p.Key] = src.catalog.Listed(p.CatalogID)
		}
	}

	report := modelsReport{Providers: []modelsProvider{}}
	found := false
	for _, g := range modelsetup.ServedModels(hosted, src.lists, src.catalog, cfg.ModelList()) {
		p := modelsProvider{
			Name:   g.Provider.Name,
			Key:    g.Provider.Key,
			KeyEnv: g.Provider.KeyEnv,
			HasKey: config.LookupKey(g.Provider.KeyEnv) != "",
			Models: []modelsModel{},
			served: g.Models,
		}
		if err := failed[p.Key]; err != nil {
			p.Error = err.Error()
		}
		for _, m := range g.Models {
			found = true
			if m.Unusable != "" {
				p.Unusable = append(p.Unusable, modelsUnusable{Model: m.Candidate.ID, Name: m.Row.Name, Reason: m.Unusable})
				continue
			}
			p.Models = append(p.Models, modelsModelOf(cfg, m))
		}
		report.Providers = append(report.Providers, p)
	}
	if !found && len(failed) > 0 {
		return modelsReport{}, errors.New("no provider's models could be fetched, and there is no earlier copy of them")
	}
	return report, nil
}

// modelsModelOf is a model as the ACP model setting gives it: the same id,
// name and effort levels.
func modelsModelOf(cfg *config.Config, m modelsetup.Served) modelsModel {
	out := modelsModel{ID: m.Row.ID, Model: m.Candidate.ID, Name: m.Row.Name, Row: m.RowIndex >= 0}
	if out.Row {
		out.ID = modelID(m.Row, m.RowIndex)
	}
	if out.Name == "" {
		out.Name = m.Row.Model
	}
	if meta := effortMeta(cfg, m.Row); meta != nil {
		out.Efforts, out.DefaultEffort = meta.Efforts, meta.DefaultEffort
	}
	return out
}

// print writes the report for a person: a block per provider, a line per
// model with what :setup says about it, and a star on those already rows.
func (r modelsReport) print(w io.Writer) error {
	rows := false
	for i, p := range r.Providers {
		if i > 0 {
			fmt.Fprintln(w)
		}
		key := "has a key"
		if !p.HasKey {
			key = "no key; sign in with: kvit-coder auth login --provider " + p.Key
		}
		count := fmt.Sprintf("%d models", len(p.Models))
		if len(p.Models) == 1 {
			count = "1 model"
		}
		fmt.Fprintf(w, "%s: %s, %s\n", p.Name, count, key)

		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		n := 0
		for _, m := range p.served {
			if m.Unusable != "" {
				continue
			}
			mark := " "
			if p.Models[n].Row {
				mark, rows = "*", true
			}
			fmt.Fprintf(tw, "%s %s\t%s\t%s\n", mark, p.Models[n].ID, p.Models[n].Name, m.Candidate.Detail())
			n++
		}
		if err := tw.Flush(); err != nil {
			return err
		}

		var reasons []string
		byReason := map[string][]string{}
		for _, u := range p.Unusable {
			if byReason[u.Reason] == nil {
				reasons = append(reasons, u.Reason)
			}
			byReason[u.Reason] = append(byReason[u.Reason], u.Model)
		}
		for _, reason := range reasons {
			fmt.Fprintf(w, "  Not usable (%s): %s\n", reason, strings.Join(byReason[reason], ", "))
		}
	}
	if rows {
		fmt.Fprintln(w, "\n* already one of your models")
	}
	_, err := fmt.Fprintln(w, "\nkvit-coder -m <id> -p \"…\" runs a turn on a model and adds it to your models; its provider needs a key.")
	return err
}
