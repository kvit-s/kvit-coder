package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/kvit-s/kvit-coder/internal/config"
	"github.com/kvit-s/kvit-coder/internal/llm"
)

// `kvit-coder decide` sends one request to a decision model of the OpenCode Go
// subscription and prints the answer. A decision model answers typed questions
// (yes or no, a choice, a score) with probabilities instead of writing text,
// over a protocol of its own, so it cannot be a row of models:. The command is
// for a program that wants such an answer and must not read the key itself.

const (
	// decideBaseURL is api.systemone.base_url of the decision models in
	// https://opencode.ai/zen/go/v1/models. The same path without /go is
	// OpenCode's pay-as-you-go address, which charges the account's balance.
	decideBaseURL = "https://opencode.ai/inference/go/systemone/v1"
	decideKeyEnv  = "OPENCODE_API_KEY"
	// decideTimeout bounds the whole exchange, from connecting to the last
	// byte of the answer.
	decideTimeout = 10 * time.Second
	// decideErrorMax is how many characters of an error are printed, for an
	// answer that is a whole web page.
	decideErrorMax = 500
)

// decideUsage is the text for `kvit-coder decide --help` and a mistyped
// decide command.
func decideUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: kvit-coder decide [--base-url <url>] < request.json")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Sends the JSON request on standard input to a decision model of the OpenCode Go")
	fmt.Fprintln(w, "subscription and prints the answer, both unchanged. It makes one attempt of at most")
	fmt.Fprintf(w, "%.0f seconds, runs no turn, and writes neither text to a log or a session.\n", decideTimeout.Seconds())
}

// runDecide implements "kvit-coder decide". Like acp and auth it is
// intercepted before flag.Parse, so no log file is opened.
func runDecide(args []string, stdin io.Reader, stdout, stderr io.Writer, timeout time.Duration) int {
	fs := flag.NewFlagSet("decide", flag.ContinueOnError)
	fs.SetOutput(stderr)
	baseURL := fs.String("base-url", decideBaseURL, "address the request goes to, without the final /systemone")
	fs.Usage = func() {
		decideUsage(stderr)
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
		fmt.Fprintf(stderr, "kvit-coder decide: unexpected argument %q\n\n", fs.Arg(0))
		fs.Usage()
		return 2
	}

	key := config.LookupKey(decideKeyEnv)
	answer, err := decide(stdin, *baseURL, key, timeout)
	if err == nil {
		_, err = stdout.Write(answer)
	}
	if err != nil {
		fmt.Fprintf(stderr, "kvit-coder decide: %s\n", decideErrorLine(err, key))
		return 1
	}
	return 0
}

// decideErrorLine is err as one line of bounded length, whatever the server
// wrote, and without the key should the server have quoted it. The key is
// taken out before the line is cut, which could otherwise leave half of it.
func decideErrorLine(err error, key string) string {
	line := strings.Join(strings.Fields(err.Error()), " ")
	if key != "" {
		line = strings.ReplaceAll(line, key, "[key]")
	}
	if r := []rune(line); len(r) > decideErrorMax {
		line = string(r[:decideErrorMax]) + "…"
	}
	return line
}

// decide posts what request holds to the decision endpoint under baseURL and
// returns the body of its answer.
func decide(request io.Reader, baseURL, key string, timeout time.Duration) ([]byte, error) {
	body, err := io.ReadAll(request)
	if err != nil {
		return nil, fmt.Errorf("the request could not be read from standard input: %w", err)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, errors.New("there is no request on standard input")
	}
	if key == "" {
		return nil, fmt.Errorf("there is no key for OpenCode Go: none is saved under %[1]s in ~/.kvit-coder/credentials.json, and $%[1]s is not set (kvit-coder auth login --provider go saves one)", decideKeyEnv)
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/systemone", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "kvit-coder")

	// A redirect is an answer like any other that is not 200: following it
	// would send the person's text to an address nobody named.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	var answer []byte
	if err == nil {
		defer resp.Body.Close()
		answer, err = io.ReadAll(resp.Body)
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return nil, fmt.Errorf("no answer within %v", timeout)
	case err != nil:
		return nil, fmt.Errorf("the request failed: %w", err)
	case resp.StatusCode != http.StatusOK:
		message := llm.ProviderMessage(answer)
		if strings.TrimSpace(message) == "" {
			message = http.StatusText(resp.StatusCode)
		}
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, message)
	case !json.Valid(answer):
		// Such as the web page a wrong --base-url leads to.
		return nil, fmt.Errorf("HTTP %d, but the answer is not JSON", resp.StatusCode)
	}
	return answer, nil
}
