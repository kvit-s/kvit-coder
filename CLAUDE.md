# kvit-coder — notes for an agent working in this repository

## What this program is

A coding agent written in Go. It sends a conversation to an OpenAI-compatible
model endpoint, receives tool calls, runs them against a workspace directory,
feeds the results back, and repeats until the model answers without asking for a
tool.

The target is a capable hosted reasoning model — the default config points at
Muse Spark 1.3 through opencode.ai, over OpenAI's Responses API with a 1M-token
context. It was originally written for models running on local hardware, where
the engineering problem was compensating for models that mis-format tool calls,
repeat themselves, and miscount line numbers. That machinery still exists but is
off by default. **Do not treat the compensation code as the normal path.**

## Build, test, run

```bash
scripts/build.sh         # both binaries into the repository root
go test ./...            # all green as of September 2026; keep it that way
go test -race ./...      # what GitHub runs; needs a C compiler. Run it before you finish
go vet ./...
```

`scripts/build.sh` takes `--release` (stripped, `-trimpath`), `--race`, and a
target name (`coder` or `ui`) to build only one. It is the same two
`go build -o <name> ./cmd/<name>` commands with the git version stamped in.
`scripts/release.sh` is the tagged-release build and refuses a dirty tree.

Go 1.25. Direct dependencies are bubbletea/bubbles/lipgloss for the terminal UI,
zap for logging, yaml.v3, go-difflib, fatih/color, and `mvdan.cc/sh/v3` for
parsing shell commands into a syntax tree.

`./kvit-coder` is headless and needs `-p "<prompt>"` (or `-pq` for just the final
answer). `./kvit-coder-ui` is the interactive front end; it does not link the
agent, it spawns `kvit-coder` as a child process per turn.

`scripts/install.sh` symlinks both binaries into `~/.local/bin`, plus `kc` for
the headless agent and `kcu` for the front end, so a session can be started in
any directory. With no `-config`, both binaries take the first of
`$KVIT_CODER_CONFIG`, `./config.yaml`, `~/.kvit-coder/config.yaml`, and
`config.yaml` beside the binary with symlinks resolved
(`internal/config/discover.go`); a `config.yaml` with no `llm:` or `models:`
section is skipped as another program's file. The directory the command runs in
is the workspace, because `workspace.root` is `"."`.

On Windows the release has an installer, built by `scripts/package-installer.sh`
from `scripts/windows-installer.iss` with Inno Setup (a Windows program; the
script runs under Git Bash or in WSL). It installs per user into
`%LOCALAPPDATA%\Programs\kvit-coder`, adds that folder to the user PATH, and
makes `kc.exe` and `kcu.exe` as hard links beside the two programs. Hard links
are not followed by `update.Resolve`, so `:update` and `kvit-coder update`
replace both names of each program (`internal/update`, `windowsShortNames`).
`scripts/test-installer.ps1`
installs, checks and uninstalls it; CI runs it on every push.

The icon is `packaging/icons/kvit-coder.svg`. Kvit Works finds it by name and
draws it on the project's rail tile. The Windows programs get it from the
`rsrc_windows_amd64.syso` and `rsrc_windows_arm64.syso` files in
`cmd/kvit-coder` and `cmd/kvit-coder-ui`, which `go build` links into every
Windows build of those packages; the installer takes `kvit-coder.ico`. The
`.syso` files also hold the description Task Manager shows ("kvit-coder",
"kvit-coder agent") and a version, "dev" as committed.
`packaging/icons/make-syso.sh <version>` rewrites them with a release's
version: goreleaser's before hook, `package-portable.sh` and
`package-installer.sh` run it before building and run it again with no
version afterwards, which restores the committed bytes. After editing the
SVG, run `go -C packaging/icons run .` (a module of its own, because its
renderer needs cgo) and then `packaging/icons/make-syso.sh`.

## The two facts that shape everything

**One operating-system process per turn.** The agent starts, reads the session
from disk, runs one instruction, appends what happened, and exits. The driver
starts it again for the next one. Nothing that must outlive a turn may live in
memory — it goes in the session directory. A wedged turn ends when its process
does.

**A session is a directory, not a file:**

```
~/.kvit-coder/sessions/<name>/
    history.jsonl   append-only, one timestamped event per line
    meta.json       created/touched times, workspace, model, first prompt
    proc/           pidfiles and logs for background processes
    inbox/          files dropped here reach the model next iteration
    tmp/            tool output too large to put in a message
    pastes/         long pastes from kcu's composer, which the model reads
```

See `internal/session/session.go` for the authoritative version of this.

## Package map

| Package | Lines | What it does |
|---|---:|---|
| `internal/tools` | 12,700 | Tool implementations: read, three edit modes, write, search, shell, batch, question, background processes |
| `internal/office` | 9,900 | Word, Excel and PowerPoint to Markdown for Read. Copied from docstomd-go; see below |
| `internal/agent` | 2,600 | The run loop, plus the weak-model machinery: loop detection, backtracking, anomaly interrogation |
| `internal/mcp` | 1,600 | Model Context Protocol client, stdio and HTTP transports |
| `internal/safety` | 1,550 | Path-safety modes and their `/dev/tty` prompting |
| `internal/prompt` | 1,400 | System prompt generation from templates in `prompts/` |
| `internal/ui` | 1,100 | Terminal output formatting |
| `internal/config` | 1,050 | YAML config and path permissions |
| `internal/llm` | 890 | HTTP client, chat-completions and Responses protocols, response normalization |
| `internal/permissions` | 760 | Shell command permission from the parsed syntax tree |
| `internal/session` | 1,750 | The session directory above, and the context built from it after compaction (`LoadContext`) |
| `internal/compaction` | 690 | Shortening the context as it nears the window: the tier formula, the rewrite and its record. See `docs/compaction.md` |
| `internal/procs` | 510 | Background process registry |
| `internal/modelsetup` | 1,400 | What kcu's `:setup` needs: known providers, the models.dev catalog, endpoint model lists, row building, the test request. Also the copies of the catalog and the lists in `~/.kvit-coder/cache`, and the models each provider offers beside the rows, which `kvit-coder acp` lists, and every model they serve, which `kvit-coder models` prints (`offers.go`, `cache.go`) |
| `internal/repl`, `internal/tui`, `internal/inbox`, `internal/stats`, `internal/workspace` | <350 each | |

Tools are registered in `internal/tools/setup.go`. Adding one touches that file
and the tool's own file. Registered names use dotted namespaces: `Read`, `Edit`,
`Edit.confirm`, `Search`, `Shell`, `Shell.start`, `Shell.output`, `Observe.wait`,
`Batch`, `Question`, `Finish`, `Web.search`, `Web.fetch`,
and `mcp.<server>.<tool>`.

A **tool group** (`internal/tools/group.go`, configured under `tool_groups:`) is
one registered tool standing in for a set of tools the model cannot see until it
asks. Called with no arguments it returns the group's instructions and every
member with its parameters; called with a name and arguments it runs that member.
`Web.browsing` is the one group configured, and it holds Playwright's 24 browser
tools: advertising them costs about 7,400 tokens of schema and 43 tools in every
request, while behind the group the same configuration costs 20 tools and about
3,400. Members are held, never registered, so they are absent from
`Registry.Specs()` and from the system prompt.

## Things that will mislead you

**`agent.profile` decides whether half of `internal/agent` runs.** `strong` is
the default and skips backtracking, the duplicate-call kill switch, the confirm
handshake before an edit applies, scraping tool calls out of prose, fuzzy
matching, indentation repair, anomaly interrogation, and retrying an empty
answer. `weak` turns all of it on. Code in `backtrack.go`, `loopdetector.go` and
`interrogate.go` is live but not on the default path — check the profile gate
before concluding a change there affects anything.

**A reply with no tool call is checked before it ends the turn, under both
profiles.** `internal/agent/unfinished.go` reads it for a sentence about the
next step, a call written as text, a repetition loop or a cut-off, and answers
such a reply with a nudge to go on (`agent.unfinished_nudges`, default 3). The
run's last line and exit status say how the turn ended (`docs/cli.md`, "How a
turn ended"), and programs that run kvit-coder headless act on both. Why it
exists is in `docs/unfinished-replies.md`. Under `--until-done` (a flag only,
never a config key, held in `cfg.Agent.UntilDone`) the reading decides only
the nudge's wording: every reply with no tool call is nudged, and only a
`Finish` call ends the turn (`internal/tools/finish.go`, `nudgeUntilDone` in
`runner_iteration.go`). kvit-hub runs its write-ups this way. An ACP client
that sends `_meta.kvit.askNext` adds a second check
(`internal/agent/asknext.go`): a turn that wrote a file or ran a command that
does more than look, and asked no question since, is told to ask what to do
next before it may end, at most twice in a row.

**Tool specs are sorted deterministically on purpose.** The prompt prefix must
stay byte-identical between requests so the server-side cache keeps hitting. Do
not introduce map-iteration order into prompt generation.

**A tool group's members arrive as a tool result, never by changing the tool
specs.** The specs sit ahead of the whole conversation in the prompt cache, so
adding tools mid-session invalidates every message after them — on a long
conversation that costs far more than carrying the tools would have. Appending
to the history is what the cache absorbs, and the result replays on later turns
without being sent again. Do not "fix" this by registering a group's members
when it is opened.

**A server under a group is not dialed at startup.** `Manager.Defer` holds it
back and `ToolsForServers` describes its tools from
`~/.kvit-coder/mcp/tools-<hash>.json`, so opening a group starts nothing; the
`lazyClient` in `internal/mcp/deferred.go` dials on the first real call. The
cache key is the resolved command line, and it has a one-week time-to-live
because a server launched as `@latest` changes its tools when it is updated.

**A turn's cost is counted where requests are sent, through the context.**
`internal/llm/cost.go` reads OpenCode's cost from each reply and adds it to the
`CostMeter` in the request's context, which `kvit-coder acp` puts there and
sends as `_meta.kvit.turnCost` (`docs/cli.md`, "What a turn cost"). A model
request made for a turn must therefore use a context derived from the turn's,
or its cost is missing from the total. `stats.TotalCost` and the session's cost
are separate and come only from OpenRouter's generation stats.

**An ACP client is told a background command ended only after the model was.**
Kvit Works ends a turn, and closes the process, once every command it was told
of has ended. `reportTasks` (`cmd/kvit-coder/acp_report.go`) therefore holds
back one that ended by itself until the registry has it as told to the model,
and a pass such a command wakes reports ends only when it is over. The client is
told of each command through `ToolContext.SetOnProcessStart` rather than from
`Shell.start`'s result, which a `Batch` or a tool group wraps in its own;
`Observe.add` is left out because its command never ends by itself. Background
subagents never outlive the turn: the model is reminded of them before it ends
one (`SubagentTool.BeforeEnd`), and `repl.RunTurn` stops what is left
(`Runner.StopSubagents`).

**`KVIT_RUN_ID` pins the backend.** The opencode.ai endpoint routes by the
`x-opencode-session` header, so two agents running at once must not share a
value, and reopening a session must reuse its old one or the prompt cache is
cold. `session.RunIDFor` derives it from the session name.

**`config.Load` reads more than the file it is given.** It also reads
`~/.kvit-coder/models.yaml` (model rows kcu's `:setup` saved, appended after
the file's own), `~/.kvit-coder/credentials.json` (keys by variable name,
used when the variable is unset, for models and for `Web.search`) and
`~/.kvit-coder/tools.yaml` (whether `Web.search` and `Web.fetch` are on,
unless the file sets `enabled:` itself), in `internal/config/userfiles.go`.
`KVIT_CODER_SHELL_DEFAULT_TIMEOUT` and `KVIT_CODER_SHELL_MAX_TIMEOUT` in the
environment win over the file's two shell time limits, and
`KVIT_CODER_SUBAGENT_TIMEOUT` over `subagent.timeout_s`; Kvit Works sets them. A test
that calls `Load` would see the machine's own files, which is why
`internal/config` and `internal/tui` have a `TestMain` that points `HOME` at
an empty directory. kcu never writes `config.yaml`. An `llm:` block still
naming the old example's `your-model` at `http://localhost:8080/v1` counts as
no model. The design is `spec/configing.md`.

**`Session.Load()` is the whole conversation; what the model is sent is
`Session.LoadContext()`.** After a compaction the two differ: `history.jsonl`
keeps every message, and a `compaction` line says what the context replaces.
`--session-show`, the editor replay, the report card and migration read
`Load()` on purpose. A turn reads `LoadContext()`, and positions in a
compaction record count messages the way `Load()` returns them.

**Path containment is not string prefixing.** Use
`tools.NormalizeAndValidatePath`, not `strings.HasPrefix`, or
`/home/x/project-notes` counts as inside `/home/x/project`.

**`internal/office` is copied code.** Apart from `office.go` and
`model/log.go`, it is docstomd-go's office converters (MIT, notices in
`NOTICE.md`), kept close to upstream so a newer version can be copied over
it. `office.go` lists the commit and the few changes made; a fix inside the
copied packages has to be added to that list or it will be lost on the next
update.

## Documents

`docs/` holds the reference published with the program: `tools.md` (every
tool the model can call), `architecture.md` (why the program is built the way
it is), `cli.md` (every flag), `configuration.md` (every config key),
`sessions.md` (sessions, steering, command permissions, background processes),
`mcp.md` (Model Context Protocol servers, project instructions, the agent file),
`agents-ram.md` (measured memory cost per agent session) and
`unfinished-replies.md` (a model stopping half-way through jobs, measured).

The design history is in `spec/notes/`, which is not tracked: the redesign
document and its stage plan, proposals that were never built, reviews of other
agents, and `archive/` for superseded material. Read anything there as a record
of what somebody intended at the time, not as a description of the program.
`spec/notes/archive/tool-improvements.md` in particular describes weak-model
edit machinery as though it were the main path; it is not.

## Conventions

Commit messages are lowercase and say what changed and why, usually with an area
prefix: `llm: talk to endpoints that only serve the Responses API`,
`tools: read word, excel and powerpoint files as markdown`. Body paragraphs say
why the change was made; the diff already shows what changed.

Commit on `main`. This repository keeps a linear history and does not use topic
branches.
