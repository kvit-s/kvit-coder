package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/kvit-s/kvit-coder/internal/authstatus"
	"github.com/kvit-s/kvit-coder/internal/config"
	"github.com/kvit-s/kvit-coder/internal/llm"
	"github.com/kvit-s/kvit-coder/internal/modelsetup"
)

// authUsage is the text for `kvit-coder auth` with no or an unknown command.
func authUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: kvit-coder auth status [--json] [-config <path>] [-m <model> | --provider <key>]")
	fmt.Fprintln(w, "       kvit-coder auth login [-config <path>] [-m <model> | --provider <key>]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "status  says whether the provider of the model a turn would use accepts its key now.")
	fmt.Fprintln(w, "        It sends one request that needs the key (the provider's model list); no turn runs.")
	fmt.Fprintln(w, "login   asks for that provider's key, checks it, and saves it in ~/.kvit-coder/credentials.json,")
	fmt.Fprintln(w, "        where kvit-coder-ui's :keys keeps it.")
	fmt.Fprintln(w)
	fmt.Fprintf(w, "--provider names a hosted provider instead of a model: %s.\n", hostedProviderList())
}

// runAuth implements "kvit-coder auth status" and "kvit-coder auth login".
// Like steer and acp, it is intercepted before flag.Parse.
func runAuth(args []string) int {
	if len(args) == 0 {
		authUsage(os.Stderr)
		return 2
	}
	switch args[0] {
	case "status":
		return authStatus(args[1:], os.Stdout, os.Stderr, authstatus.Timeout)
	case "login":
		return authLogin(args[1:], os.Stdin, os.Stdout, os.Stderr, authstatus.Timeout)
	case "help", "-h", "-help", "--help":
		authUsage(os.Stdout)
		return 0
	}
	fmt.Fprintf(os.Stderr, "kvit-coder auth: unknown command %q\n\n", args[0])
	authUsage(os.Stderr)
	return 2
}

// authFlags are the flags both auth commands take: which configuration, and
// which of its models, as a turn is given them.
type authFlags struct {
	configPath string
	model      string
	// provider is a hosted provider's short key ("go"), for a provider
	// none of whose models is set up yet.
	provider string
}

func newAuthFlagSet(name string, stderr io.Writer, f *authFlags) *flag.FlagSet {
	fs := flag.NewFlagSet("auth "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&f.configPath, "config", "", "path to config file (default: the first of $KVIT_CODER_CONFIG, ./config.yaml, ~/.kvit-coder/config.yaml, config.yaml beside the binary)")
	fs.StringVar(&f.model, "model", "", "the model to check, as --model names it for a turn (default: the model a turn starts on)")
	fs.StringVar(&f.model, "m", "", "shorthand for --model")
	fs.StringVar(&f.provider, "provider", "", "a hosted provider to sign in to, by its short key ("+hostedProviderList()+"), in place of a model")
	fs.Usage = func() {
		authUsage(stderr)
		fmt.Fprintln(stderr)
		fs.PrintDefaults()
	}
	return fs
}

// hostedProviderList is the keys --provider takes, each with its provider's
// name: "zen (OpenCode Zen), go (OpenCode Go)".
func hostedProviderList() string {
	var parts []string
	for _, p := range modelsetup.Providers {
		if p.Kind == modelsetup.Hosted {
			parts = append(parts, fmt.Sprintf("%s (%s)", p.Key, p.Name))
		}
	}
	return strings.Join(parts, ", ")
}

// hostedProvider is the hosted provider whose short key is key.
func hostedProvider(key string) (modelsetup.Provider, error) {
	for _, p := range modelsetup.Providers {
		if p.Kind == modelsetup.Hosted && strings.EqualFold(p.Key, strings.TrimSpace(key)) {
			return p, nil
		}
	}
	return modelsetup.Provider{}, fmt.Errorf("--provider %q is not a hosted provider; use one of: %s", key, hostedProviderList())
}

// checkFlags refuses what the two commands cannot do: a model and a provider
// at once, and a provider key that names no hosted provider. Either is a
// usage error.
func (f authFlags) checkFlags() error {
	if f.provider == "" {
		return nil
	}
	if f.model != "" {
		return errors.New("-m and --provider cannot be used together: name a model or a provider")
	}
	_, err := hostedProvider(f.provider)
	return err
}

// authTarget finds the model a turn would use with these flags, the way
// prepareTurn and resolveModelSelection find it, and returns what a request
// to its provider needs; with --provider, what a request to that provider
// needs. The error is a sentence for Status.Reason.
func authTarget(f authFlags, stderr io.Writer) (authstatus.Target, error) {
	if f.provider != "" {
		return providerTarget(f, stderr)
	}
	path, note, err := config.ResolveNamed(f.configPath, config.DefaultConfigName)
	if note != "" {
		fmt.Fprintln(stderr, note)
	}
	if err != nil {
		return authstatus.Target{}, fmt.Errorf("no configuration was found: %v", err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		return authstatus.Target{}, fmt.Errorf("the configuration could not be loaded: %v", err)
	}

	list := cfg.ModelList()
	idx := cfg.DefaultModelIndex()
	if idx < 0 || idx >= len(list) {
		idx = 0
	}
	entry := list[idx]
	if ref, _ := config.SplitModelEffort(f.model); ref != "" {
		e, _, err := cfg.ResolveModel(ref)
		if err != nil {
			// A model a hosted provider offers and no row has is added by a
			// turn's -m; only its provider and key matter here, so its row
			// is built and not saved.
			if o, ok := findOffer(context.Background(), cfg, ref, stderr); ok {
				e, err = o.Row, nil
			}
		}
		switch {
		case err == nil:
			entry = e
		case len(cfg.Models) > 0:
			return authstatus.Target{}, fmt.Errorf("the model could not be selected: %v", err)
		}
		// With no models: list any other --model only renames the model at
		// the llm: block's address, which is the same provider and key.
	}
	cfg.ApplyModel(entry, "")
	if cfg.LLM.Model == "" {
		return authstatus.Target{}, fmt.Errorf("no model is set up: run kvit-coder-ui (kcu) and use :setup, or add a models: entry to %s", path)
	}
	return authstatus.TargetOf(cfg), nil
}

// providerTarget is what checking a key with a hosted provider needs: its
// address, its key variable and its headers, laid over llm.headers when a
// configuration is found. The key is checked against the provider's model
// list, which needs no model, so Target.Model is empty. A provider can be
// signed in to before any configuration exists, as on a new install.
func providerTarget(f authFlags, stderr io.Writer) (authstatus.Target, error) {
	p, err := hostedProvider(f.provider)
	if err != nil {
		return authstatus.Target{}, err
	}
	cfg := &config.Config{}
	if path, note, err := config.ResolveNamed(f.configPath, config.DefaultConfigName); err == nil {
		if note != "" {
			fmt.Fprintln(stderr, note)
		}
		if cfg, err = config.Load(path); err != nil {
			return authstatus.Target{}, fmt.Errorf("the configuration could not be loaded: %v", err)
		}
	} else if f.configPath != "" {
		return authstatus.Target{}, fmt.Errorf("no configuration was found: %v", err)
	}
	return authstatus.Target{
		BaseURL: p.BaseURL,
		Backend: llm.BackendChatCompletions,
		Key:     config.LookupKey(p.KeyEnv),
		KeyEnv:  p.KeyEnv,
		Headers: cfg.HeadersFor(config.ModelEntry{Headers: p.Headers}),
	}, nil
}

// authStatus implements "kvit-coder auth status". It exits 0 whether or not
// the model is signed in, as `claude auth status` does; 2 is a flag the
// command does not take.
func authStatus(args []string, stdout, stderr io.Writer, timeout time.Duration) int {
	var f authFlags
	fs := newAuthFlagSet("status", stderr, &f)
	asJSON := fs.Bool("json", false, "print one JSON object (the fields of `claude auth status --json`)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return 2
	}
	if err := f.checkFlags(); err != nil {
		fmt.Fprintf(stderr, "kvit-coder auth status: %v\n", err)
		return 2
	}

	var st authstatus.Status
	if target, err := authTarget(f, stderr); err != nil {
		st = authstatus.NotSignedIn(err.Error())
	} else {
		st = authstatus.Check(context.Background(), target, timeout)
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(st); err != nil {
			fmt.Fprintf(stderr, "kvit-coder auth status: %v\n", err)
			return 1
		}
		return 0
	}
	if st.LoggedIn {
		if st.Model == "" {
			fmt.Fprintf(stdout, "Signed in to %s with an API key.\n", st.Provider)
		} else {
			fmt.Fprintf(stdout, "Signed in to %s with an API key; the key works for %s.\n", st.Provider, st.Model)
		}
		return 0
	}
	fmt.Fprintf(stdout, "Not signed in: %s.\n", strings.TrimRight(st.Reason, "."))
	if st.Provider != "" {
		fmt.Fprintln(stdout, "kvit-coder auth login asks for a key and saves it.")
	}
	return 0
}

// authLogin implements "kvit-coder auth login": it asks for the key of the
// model a turn would use, checks it with the provider, and saves it in
// credentials.json under the variable name the model reads it from, which is
// what kvit-coder-ui's :keys does. A key the provider refuses is not saved,
// and at a terminal the key is asked for again. A key that could not be
// checked, because the provider did not answer or has no model list, is
// saved, as :keys saves every key, and the output says it was not checked.
//
// On a terminal the key is read without echo. Otherwise one line is read
// from standard input, so `kvit-coder auth login < keyfile` works.
func authLogin(args []string, stdin io.Reader, stdout, stderr io.Writer, timeout time.Duration) int {
	var f authFlags
	fs := newAuthFlagSet("login", stderr, &f)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return 2
	}
	if err := f.checkFlags(); err != nil {
		fmt.Fprintf(stderr, "kvit-coder auth login: %v\n", err)
		return 2
	}

	target, err := authTarget(f, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "Cannot sign in: %v.\n", err)
		return 1
	}
	provider := authstatus.ProviderName(target.BaseURL)
	if target.KeyEnv == "" {
		if target.Key != "" {
			fmt.Fprintf(stderr, "The key for %s is written in the configuration file as api_key; change it there, or give the model an api_key_env so a saved key can be used.\n", target.Model)
			return 1
		}
		fmt.Fprintf(stdout, "%s at %s is set up without a key, so there is nothing to sign in with.\n", target.Model, provider)
		return 0
	}

	credPath, _ := config.CredentialsPath()
	if target.Model == "" {
		fmt.Fprintf(stdout, "Signing in to %s.\n", provider)
	} else {
		fmt.Fprintf(stdout, "Signing in to %s for %s.\n", provider, target.Model)
	}
	fmt.Fprintf(stdout, "The key is saved under %s in %s, where kvit-coder-ui's :keys keeps it.\n", target.KeyEnv, credPath)
	if p, ok := modelsetup.HostedAt(target.BaseURL); ok && p.KeyPage != "" {
		fmt.Fprintf(stdout, "%s issues keys at %s\n", p.Name, p.KeyPage)
	}

	in, interactive := keyReader(stdin)
	for {
		fmt.Fprint(stdout, "\nAPI key (not shown; press Enter on an empty line to stop): ")
		key, err := in()
		fmt.Fprintln(stdout)
		key = strings.TrimSpace(key)
		if err != nil && !errors.Is(err, io.EOF) {
			fmt.Fprintf(stderr, "The key could not be read: %v\n", err)
			return 1
		}
		if key == "" {
			fmt.Fprintln(stdout, "Nothing was saved.")
			return 1
		}

		target.Key = key
		fmt.Fprintf(stdout, "Checking the key with %s...\n", provider)
		st := authstatus.Check(context.Background(), target, timeout)
		if st.KeyRefused {
			fmt.Fprintf(stdout, "Not saved: %s.\n", strings.TrimRight(st.Reason, "."))
			if !interactive {
				return 1
			}
			continue
		}
		if err := config.SaveCredential(target.KeyEnv, key); err != nil {
			fmt.Fprintf(stderr, "The key could not be saved: %v\n", err)
			return 1
		}
		if st.LoggedIn {
			fmt.Fprintf(stdout, "Signed in: %s accepted the key, and it is saved under %s.\n", provider, target.KeyEnv)
		} else {
			fmt.Fprintf(stdout, "Saved under %s without being checked: %s.\n", target.KeyEnv, strings.TrimRight(st.Reason, "."))
		}
		if os.Getenv(target.KeyEnv) != "" {
			fmt.Fprintf(stdout, "%s is also set in this environment; the saved key is used instead of it.\n", target.KeyEnv)
		}
		return 0
	}
}

// keyReader returns a function that reads one key, and whether it reads from
// a terminal. At a terminal the key is not echoed, and the terminal's echo is
// put back if ctrl-c ends the program while it is off.
func keyReader(stdin io.Reader) (func() (string, error), bool) {
	if file, ok := stdin.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		fd := int(file.Fd())
		return func() (string, error) {
			state, err := term.GetState(fd)
			if err == nil {
				sig := make(chan os.Signal, 1)
				signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
				done := make(chan struct{})
				defer func() {
					signal.Stop(sig)
					close(done)
				}()
				go func() {
					select {
					case <-sig:
						_ = term.Restore(fd, state)
						fmt.Fprintln(os.Stderr, "\nNothing was saved.")
						os.Exit(130)
					case <-done:
					}
				}()
			}
			b, err := term.ReadPassword(fd)
			return string(b), err
		}, true
	}
	r := bufio.NewReader(stdin)
	return func() (string, error) {
		return r.ReadString('\n')
	}, false
}
