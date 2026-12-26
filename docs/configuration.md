# Configuration reference

Every key in `config.yaml`, grouped by the section it sits in. The file is found
at the first of `$KVIT_CODER_CONFIG`, `./config.yaml`,
`~/.kvit-coder/config.yaml` (`%USERPROFILE%\.kvit-coder\config.yaml` on Windows),
and `config.yaml` beside the binary with symlinks resolved;
`config.example.yaml` in the repository root is a short working starting point.

## Windows

Native Windows needs Git for Windows (https://git-scm.com/download/win): the
agent's shell is Git's `sh.exe` (plus `grep` and `find`), resolved from `sh.exe` on
`PATH`, else derived from `git.exe`'s location (a default install puts only `Git\cmd`
on `PATH`), else the registry's install path, else the standard and per-user install
locations (`%ProgramFiles%\Git`, `%LocalAppData%\Programs\Git`). When none is found, Shell fails fast
naming Git for Windows. `cmd.exe` is never the agent's shell, so `del`/`rmdir`
/`copy` builtins are out of scope by design.

Started on its own, Git's `sh.exe` does not run Git Bash's profile and has
only the Windows `PATH`, where a default install puts none of `ls`, `cat` or
`head`. Shell and Shell.start therefore put the install's `mingw64\bin` and
`usr\bin` (and the folder `sh.exe` is in) at the front of the command's `PATH`,
in the order Git Bash uses.

The environment prompt block already prints `Platform: windows/amd64`; on
Windows it also prints the resolved `Shell path: ... (POSIX sh via Git for
Windows)` so transcripts say what ran.


## `llm`

With a `models:` list, the selected entry supplies `model`, `base_url`,
`api_backend`, `api_key` / `api_key_env`, `context` and the reasoning effort,
and the rest of this block applies to every entry; see
[`models`](#models-default_model-default_effort). Without one, these keys
describe the only model.

| Key | Description |
|-----|-------------|
| `base_url` | OpenAI-compatible API endpoint |
| `api_key` / `api_key_env` | API key or env var name |
| `model` | Model name |
| `api_backend` | Wire protocol: `chat_completions` (default), `responses`, or `messages` (Claude's API) |
| `headers` | Extra `Key=Value` request headers (`${VAR}` expanded; `${KVIT_RUN_ID}` = per-conversation ID) |
| `reasoning_effort` | Thinking budget for a reasoning model (`minimal`, `low`, `medium`, `high`, `xhigh`) |
| `effort_field` | Which field of a `chat_completions` request the effort travels in: `chat_template_kwargs` (default) or `reasoning_effort`. See below |
| `reasoning_summary` | Readable text describing a reasoning model's thinking, `responses` backend only: `auto`, `concise` or `detailed`, or `off` to suppress it. Empty follows `merge_thinking` |
| `request_timeout` | Seconds the endpoint may send nothing before the request is retried (default 600). A streamed reply that keeps arriving is let finish, up to an hour. Where replies are not streamed (`stream`), it is the longest a whole request may take |
| `stream` | `true` asks for replies as they are written, `false` for each one whole. Unset, replies from an `https://` endpoint are streamed and those from an `http://` one, usually a server on your own network, are not. See below |
| `temperature` | Sampling temperature |
| `max_output_tokens` | Max output tokens |
| `context` | Max context size for display (0 = hide) |
| `merge_thinking` | Merge the model's thinking into `content` (endpoints spell it `reasoning_content` or `reasoning`; both are read) |
| `verbose` | Tool output verbosity (0 = off, N = show up to N lines) |
| `generation_stats` | Ask the endpoint for per-request cost and native token counts (OpenRouter only; default false). OpenCode gives a request's cost in the reply, with nothing to turn on; see [What a turn cost](cli.md#what-a-turn-cost) |

**Endpoints that only serve `/responses`.** Some hosted models are offered only
through OpenAI's Responses API and answer `/chat/completions` with an error.
Setting `api_backend: "responses"` makes kvit-coder speak that protocol
instead: tool calls and results are translated on the way out and back, and the
opaque thinking blocks a reasoning model returns are replayed to it on the
following request so a tool loop keeps its train of thought. `headers` covers
endpoints that also demand a routing or session header of their own.
[`docs/models.md`](models.md) has a working example.

**Streamed replies.** A streamed reply is put back together before anything
else sees it, so the terminal, the session and the tools work the same either
way; what changes is that `request_timeout` limits silence rather than the
length of a reply. A connection that closes part-way through a reply, or an
error the endpoint sends in the middle of one, is retried as a failed request
is. An endpoint that refuses a request because it asks for a stream is asked
again for a whole reply, for the rest of that turn. Local servers are left on
whole replies because several of them read a model's tool calls less reliably
while streaming; set `stream: true` to try it, or raise `request_timeout` when
a slow machine needs longer.

**Where the effort goes on `/chat/completions`.** The `responses` backend has
one place for the reasoning effort, `reasoning.effort`, and always uses it.
Chat completions has two, and they are not interchangeable:

- `chat_template_kwargs` — the effort is passed to the model's chat template as
  `chat_template_kwargs.reasoning_effort`. This is how a model served by a local
  llama.cpp or vLLM reads it; Qwen's template does. It is the default.
- `reasoning_effort` — the top-level field of the same name, which is OpenAI's
  own spelling and what hosted gateways read. opencode.ai's `/chat/completions`
  wants this one.

An endpoint sent the spelling it does not read answers normally and thinks for
as long as it likes, so the wrong value here costs nothing visible: the effort
picked with `:eN` simply never arrives, and nothing says so. Set `effort_field`
per model in the `models:` catalog, next to `api_backend`. The same model can be
served either way by different providers, so it is a property of the endpoint
rather than of the model.

An endpoint that routes by a session header sends every request carrying the
same header value to one backend, so two agents sharing a value compete for the
same prompt cache. `${KVIT_RUN_ID}` in a header expands to an ID derived from
the session name, which keeps concurrent conversations apart while sending
every turn of one conversation to the backend that already holds its prompt
cache. Setting `KVIT_RUN_ID` in the environment pins a value instead.

## `models`, `default_model`, `default_effort`

`models:` lists the models to switch between: `:m1`, `:m2`, ... in
kvit-coder-ui, in list order, or `--model` headless. Both also take an entry's
`id`, `name` or `model`, as in `:m my-model` or `--model my-model`. [`models.md`](models.md) has worked entries
for OpenCode.

| Entry key | Description |
|-----|-------------|
| `id` | Short name for `--model` / `-m` and `default_model` |
| `name` | Display name in the UI |
| `model` | Model id sent to the endpoint |
| `base_url` / `api_backend` / `api_key` / `api_key_env` / `context` | As in `llm`, for this entry |
| `effort_field` | As in `llm`, for this entry; empty uses the `llm` value |
| `efforts` | The levels offered as `:e1`, `:e2`, ...: each has `value`, an optional `label` shown in its place, and `default: true` on the level to start at. An entry without `efforts` is a model without reasoning, and switching to it clears the effort |
| `profile` | `strong` or `weak` for this entry; empty uses `agent.profile` |
| `summarizer` | `true` on at most one entry, which writes each session's short title from its first prompt |
| `headers` | Extra `Key=Value` request headers for this entry, as in `llm.headers` and with the same `${VAR}` expansion. They are sent on top of `llm.headers`, and one with the same name (in any case) replaces the `llm.headers` value |

The `llm` keys that an entry also has are not a dependable fallback for it.
An entry without `api_key` / `api_key_env` is sent no key at all, and one
without `base_url`, `api_backend` or `context` keeps the value already in
effect, which is the `llm` value for the starting entry and the starting
entry's after a switch. Give every entry all of them. The rest of `llm` —
`headers` (under the entry's own), `merge_thinking`, `reasoning_summary`,
`request_timeout`, `stream`, `temperature`, `max_output_tokens`, `verbose`,
`generation_stats` — applies to whichever entry is selected.

An entry's key is the one saved under its `api_key_env` name in
`credentials.json` (below), else the environment variable of that name, else
its literal `api_key`. `llm.api_key_env` is looked up the same way.

| Key | Description |
|-----|-------------|
| `default_model` | The entry a new session starts on: an `id`, `name`, 1-based index or `model`, including an entry from `models.yaml`. Empty means the entry whose `model` matches `llm.model`, else the first |
| `default_effort` | The starting effort for an entry with no `default: true` level when `llm.reasoning_effort` is empty too |

### Models and keys saved beside the config

Three files in `~/.kvit-coder/` (`%USERPROFILE%\.kvit-coder\` on Windows) are
read together with whichever `config.yaml` is used, by kvit-coder-ui and by
every turn of the agent. kvit-coder-ui's [`:setup`](cli.md#setting-up-models),
`:models` and `:keys` write them; they can also be written by hand, and
`config.yaml` is never written by a program.

`models.yaml` holds entries in the format above, under a `models:` key and
nothing else; any other key is an error naming the file. Its entries are
added after the `models:` entries of `config.yaml`, so `:m1`, `:m2`, ... keep
pointing where they did, and an entry whose `id` `config.yaml` already uses is
left out. When `config.yaml` has no `models:` list but its `llm:` block names
a model, that model stays the first entry and the saved ones follow it. A
`config.yaml` that still names the placeholder the example configuration
shipped with until October 2026 (`model: your-model` at
`http://localhost:8080/v1`) counts as naming no model.

```yaml
models:
  - id: kimi-k3-go
    name: "Kimi K3 (Go)"
    model: "kimi-k3"
    base_url: "https://opencode.ai/zen/go/v1"
    api_backend: "chat_completions"
    effort_field: "reasoning_effort"
    api_key_env: "OPENCODE_API_KEY"
    context: 1048576
    headers:
      - "User-Agent=kvit-coder"
      - "x-opencode-session=kvit-coder-${KVIT_RUN_ID}"
```

`credentials.json` holds API keys under the name of the environment variable
an `api_key_env` gives. A key saved there is used before the variable of the
same name, so a key entered with `:keys` replaces an older one still exported
by a shell profile; the variable is used when nothing is saved under its name:

```json
{ "OPENCODE_API_KEY": "the key from the console" }
```

The agent reads the key from the file itself, so it is not placed in the
environment that the commands it runs inherit. Keep the file readable only by
you (`chmod 600 ~/.kvit-coder/credentials.json`). A file that is not valid
JSON stops kvit-coder at startup with the file's name.

`tools.yaml` says whether [web search and page fetch](#web-search-and-page-fetch)
are on, in the same form as the `tools:` block of `config.yaml` and with
nothing else in it; any other key is an error naming the file. A tool whose
`enabled:` is written in `config.yaml`, `true` or `false`, follows
`config.yaml`, and kvit-coder-ui shows it as set there.

```yaml
web:
  search:
    enabled: true
  fetch:
    enabled: true
```

## `workspace`

| Key | Description |
|-----|-------------|
| `root` | Workspace root directory |
| `lock` | Refuse to start when another agent is working in this directory (default: `false`) |
| `path_safety_mode` | `allow` (what `--yolo` sets), `block`, `warn`, `ask_once` (default), `ask_always` |
| `allowed_paths` / `allowed_read_paths` | Paths allowed outside workspace |
| `denied_paths` | Explicitly denied paths |
| `denied_write_paths` | Paths that may be read and never written, inside the workspace as well |
| `read_only_root` | The workspace may be read, and written only where `allowed_paths` names (default: `false`) |

## `agent`

| Key | Description |
|-----|-------------|
| `profile` | `strong` (default) or `weak` — see below |
| `max_tool_iterations` | Max tool calls per run |
| `unfinished_nudges` | How many replies in a row may stop without a tool call before the work is done, each answered by telling the model to go on, before the turn ends as `unfinished` (default 3; 0 ends the turn on the first). Under `--until-done` it counts every reply without a tool call, whatever it says. See [How a turn ended](cli.md#how-a-turn-ended) |
| `agent_file` | Path to agent instructions file |
| `project_instructions.enabled` | Load project instructions before `-p` prompts (default true; `--no-project-instructions` turns them off for one run) |
| `project_instructions.path` | Project instructions file path; relative paths resolve from the launch directory (default `CLAUDE.md`, or `AGENTS.md` where there is no `CLAUDE.md`; a path set here is the only file looked for; files it refers to as `@path` are [loaded with it](mcp.md#project-instructions); `--project-instructions <path>` names another for one run) |

**Profiles.** The profile also chooses the system prompt. Under `strong` it is
the environment this session is running in, how the session works (steering,
background processes, questions, interruption), and each tool's failure modes —
about 4KB. Under `weak` it keeps the numbered workflow, the worked editing
example and the long tool documentation, about 7KB.

A lot of the loop exists to catch a model getting confused:
backtracking away from a bad tool call, ending a turn after three identical
calls, a confirm handshake before an edit is applied, scraping tool calls out of
prose, fuzzy matching and indentation repair, asking the model to explain an
anomaly, retrying an empty answer, and keeping `sed -i`, `eval` and interpreter
one-liners away from a model that would use them instead of the Edit tool. On a model that does not make those mistakes each
one is a tax — a retry that discards good work, a handshake that costs two round
trips per edit, a fuzzy match that silently edits the wrong lines, a refusal to
run a command the model had good reason to run. `profile: strong`, the default,
skips all of it; `profile: weak` reproduces the earlier behaviour exactly.

`agent.profile` is the default for every model. A `models:` entry may set its
own `profile:` (`strong` or `weak`) to override it for that model — a strong
hosted model and a weak local one can share one config that way. Switching
models with `:mN` (or `--model` headless) takes the new entry's profile from
the next turn on; `:h` names each entry's effective profile once any entry
sets one.

## `compaction`

How a session's conversation is shortened as it nears the model's context
window (`llm.context`, or the selected `models:` entry's `context`). The whole
design, with the reasoning behind each number, is in
[compaction.md](compaction.md). An absent section means compaction on with the
defaults below, and a zero in the file also means the default.

| Key | Description |
|-----|-------------|
| `auto` | Compact without being asked (default `true`). Off, a session runs until the window is full, and `:compact` / `--compact` still work |
| `thinking_cutoff_fraction` | Share of the window at which a turn stops merging the model's readable thinking into its answers, and stops asking for it (default `0.8`); reaching the compaction point first does the same |
| `keep_recent_tokens` | How much of the turn in progress, counted back from its end, is kept word for word when the context is rewritten (default `20000`, at most an eighth of the window) |
| `compacted_turn_tokens` | Budget for the model's compacted version of the turn in progress, and for its summary of older turns (default `0`: a 32nd of the window, between 4k and 32k) |
| `step_tokens` | Least room kept for one more step, a reply and its tool results (default `16000`, at most a 16th of the window) |
| `turn_headroom_ratio` | Share of the turn's own length that is kept free: a turn that has added 500k tokens is compacted once fewer than 250k are left (default `0.5`) |
| `older_turns_fraction` | Share of the window above which a rewritten context also has its oldest turns summarized by the model (default `0.2`) |
| `instructions` | Appended to every compaction and summary request |
| `model` | The `models:` entry that writes compacted text, by anything `--model` accepts. Empty uses the session's own model and client, whose prompt cache the compaction request reuses |

A rewrite happens when the request about to be sent would leave less of the
window free than `max(compacted_turn_tokens + step_tokens, turn_headroom_ratio
× the turn's length)`, the second term capped at half the space the last rewrite
left. Finished turns become what the user said and the answer they ended with;
the turn in progress becomes its own words, the model's compacted text, and its
last `keep_recent_tokens` word for word. Each rewrite is recorded in
`history.jsonl`, so the next turn sends the same context.

## `tools`

Each tool group has `enabled: true/false` plus tool-specific options:

- **`edit.mode`** — `"lines"`, `"searchreplace"`, or `"patch"`
- **`edit.preview_mode`** — Stage edits and overwrites for confirmation, which is
  what registers `Edit.confirm`/`Edit.cancel` and `Write.confirm`/`Write.cancel`.
  Off under `agent.profile: strong`, where Write overwrites directly.
- **`edit.fuzzy_threshold`** — Fuzzy matching for searchreplace mode (0 = exact only)
- **`edit.read_before_edit_msgs`** — Require a read within N messages before editing
- **`shell.allowed_commands`** / **`shell.disallowed_commands`** — Command allow/blocklists
- **`glob.max_results`** — Paths returned per Glob call (default 100); above truncates with a flag
- **`shell.default_timeout`** / **`shell.max_timeout`** — Seconds a command gets, and the ceiling a call may ask for (default 120 and 600).
  Two environment variables win over these keys, so that another program can start
  kvit-coder with its own limits and leave the config file alone:
  `KVIT_CODER_SHELL_DEFAULT_TIMEOUT` and `KVIT_CODER_SHELL_MAX_TIMEOUT`, each a whole
  number of seconds. They apply to `kvit-coder acp`, to `-p` runs and to the commands
  of subagents. If a variable is not a whole number above zero, it is ignored
- **`shell.expose_model_keys`** — Leave the models' API keys in the environment of the commands the model runs (default false; see [The keys commands do not get](sessions.md#the-keys-commands-do-not-get))
- **`batch.enabled`** — Run several independent tool calls in one request
- **`procs.enabled`** — Background processes that outlive a turn (`Shell.start`, `Observe.wait`, …)
- **`procs.kill_on_exit`** — Stop everything the session started when a turn is interrupted (default true)
- **`question.enabled`** — Let the model ask you a question and wait for the answer
- **`question.timeout`** — Seconds a run with no terminal waits for an answer (default 0: fall back at once)
- **`web.api_key_env`** — Name of the environment variable holding the search API key (default `BRAVE_API_KEY`); a key saved under that name in `credentials.json` is used before the variable. The key is named rather than written into the file because it is usually shared with other programs
- **`web.search.max_attempts`** — Tries before giving up on a rate-limit refusal (default 4). The provider allows one request per second shared across everything using the key, and refuses the excess rather than queueing it; a refusal costs no quota, so retrying is cheap next to handing the model a failure
- **`web.usage_log`** — JSONL record of what was searched and when. Not a counter: the quota is account-wide and only the provider can see what other machines spent, which is why the response's `x-ratelimit-*` headers are read instead
- **`web.fetch.max_bytes`** / **`web.fetch.timeout`** — Ceiling on HTML read, and seconds for one page (defaults 5 MB and 30)
- **`subagent.enabled`** — Delegate to a child agent with its own context (research read-only, or general which may edit)
- **`subagent.max_child_iterations`** — Cap per child; child_max = min(this, parent remaining) (default 50)
- **`subagent.timeout_s`** — Seconds one subagent may run, from its start to its answer (default 300).
  Time its commands spend waiting counts too. When the time is up, the subagent is
  stopped and the model gets what it had written so far. The descriptions of `Subagent`
  and `Subagent.start` tell the model the limit in force. The environment variable
  `KVIT_CODER_SUBAGENT_TIMEOUT`, a whole number of seconds, wins over this key, as the
  two for `shell` do over theirs. It applies to `kvit-coder acp` and to `-p` runs, and
  to subagents in the background too. If it is not a whole number above zero, it is
  ignored
- **`subagent.result_max_chars`** — Head kept inline; rest spills to tmp/ (default 8000)
- **`subagent.max_concurrent`** — How many subagents may run at once, counting background children and blocking runs together; a spawn beyond it fails closed so the parent backs off, collects, and retries (default 8)

### Web search and page fetch

`Web.search` queries the Brave Search API and returns titles, URLs and short
descriptions. `Web.fetch` reads one page as markdown and needs no key. Both
are off unless enabled; enabling them lets the agent reach the network.

In kvit-coder-ui, `:setup` lists web search below the model providers. Turning
it on there asks for the Brave key when none is found, saves it to
`credentials.json`, and turns page fetch on with it; the switches are saved to
[`tools.yaml`](#models-and-keys-saved-beside-the-config) and apply from the
next prompt. A first setup offers web search once a model is saved, and `:keys`
offers it after the search key is entered there. By hand, in `config.yaml`:

```yaml
tools:
  web:
    api_key_env: "BRAVE_API_KEY"   # environment variable holding the key
    search:
      enabled: true
    fetch:
      enabled: true
```

Then set the key before starting the agent:

```bash
export BRAVE_API_KEY="your-key"
```

or save it with `:keys` in kvit-coder-ui. As for a model, the key saved under
its name in `credentials.json` is used, else the variable.

To get a key, sign up on the Brave Search API page
(https://brave.com/search/api/), choose a plan (there is a free tier), and
copy the API key from the dashboard. The key is named rather than written into
`config.yaml` because it is usually shared with other programs.

## `backtrack`

Automatic retry on failed tool calls (disabled by default):

```yaml
backtrack:
  enabled: true
  max_retries: 5
  inject_user_message: false
```

## `safety`

Enterprise safety controls (all disabled by default):

```yaml
safety:
  strict_mode: false       # fail-closed on parse errors
  paranoid_mode: false      # aggressive restrictions
  audit:
    enabled: false
    log_dir: "~/.kvit-coder/safety-logs"
  git:
    block_push: false
    block_hard_reset: false
  rm:
    block_workspace_root: false
  interpreters:
    block_one_liners: false
```

## `prompts`

Optional template-based prompt system:

```yaml
prompts:
  use_templates: false
  templates_dir: ""        # override embedded templates
  hot_reload: false        # reload on each request (dev mode)
```

## `ui`

Terminal output styling, and the window title the interactive front end keeps
up to date (see [Window title](#window-title)):

```yaml
ui:
  markdown: auto           # auto | always | never; auto styles only on a terminal
  terminal_title:
    enabled: true          # false leaves the terminal's title alone
    running: "⏳"           # icon while a turn is running ("" for none)
    asking: "💬"            # icon while a prompt waits for your answer
    waiting: "💤"           # icon while nothing is running and the composer is open
```

## `updates`

Release checks and self-install. The front end asks GitHub for the latest
release at most once per interval (through the `/releases/latest` redirect, no
token), prints one line when a newer release exists, and `:update` downloads
that release's archive for the running platform, verifies it against the
release's `checksums.txt`, and replaces both binaries beside it. The headless
agent never checks on its own; [`kvit-coder update`](cli.md#kvit-coder-update)
installs a release the same way when it is run, and does not read these keys.
The model is never offered either as a tool. Development builds (`dev`,
`-dirty`) never auto-check; `:update --check` still works on demand.

| Key | Description |
|-----|-------------|
| `enabled` | Background check on/off (default on). `false` leaves `:update --check` working |
| `interval_hours` | Minimum time between automatic checks (default 24) |

`KVIT_NO_UPDATE_CHECK=1` in the environment turns the background check off
without a config edit. The last check is recorded in
`~/.kvit-coder/update-check.json`.

On Windows a running `.exe` cannot be overwritten, so the current files are
renamed aside to `.old` and the staged `.new` files take their names; the
`.old` files are removed on the next start of either program. A program can
still be running from the `.old` file of an earlier update, and Windows lets
nobody delete or replace it. That happens after `:update`, because the old
window waits, idle, for the one it restarted into, and with a long-lived
`kvit-coder acp` started before the previous update. The update then moves the
current file aside as `.old1` (then `.old2`, and so on) instead, and a later
start removes those once nothing runs from them. The short names `kc.exe` and
`kcu.exe`, which the Windows installer and both `install.ps1` scripts put
beside the programs, are replaced along with them. When even that fails, the
verified `.new` files stay staged and `:update` prints the `move /Y` commands
to run after quitting.
