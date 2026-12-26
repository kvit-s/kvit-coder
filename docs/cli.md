# Command-line flags

Every flag both binaries take. `kvit-coder` runs one turn and exits and is what
a script drives; `kvit-coder-ui` is the interactive front end, which spawns
`kvit-coder` once per turn. The root `README.md` covers what the two programs
are for; this file is the reference.


## kvit-coder

| Flag | Description | Default |
|------|-------------|---------|
| `-p <prompt>` | Run with prompt and exit | - |
| `-pq <prompt>` | Quiet mode: only print final response | - |
| `-image <path>` | Attach an image file to the prompt (repeatable). The Nth file is `[imageN]`, the label `kvit-coder-ui` puts in its text for a pasted picture. The model is sent each picture right after the line of the prompt that first names it, by that label or by the path as given (`@shot.png` names `shot.png`), and after the prompt when the prompt names it neither way | - |
| `-paste <path>` | Attach a text file as pasted text (repeatable). The file is copied into the session's `pastes/`, and the prompt gets a line naming it `[pasteN]`, in the order given, with its size and the copy's path, for the model to read. `kvit-coder-ui` sends a long paste this way | - |
| `-config <path>` | Config file path | first found (see [Configure](#configure)) |
| `-model <name>` | Override model: a row of the config's `models:` or `models.yaml` by number, id, name or model id, with `:effort` after it if wanted (`glm-5.3-go:max`). An id that only a hosted provider offers, as [`kvit-coder acp`](#kvit-coder-acp) lists them (`deepseek-v4.1-flash-go`), adds that model's row to `models.yaml` first | from config |
| `-base-url <url>` | Override LLM endpoint | from config |
| `-agent-file <path>` | Append file content to system prompt | - |
| `--project-instructions <path>` | Read this file as the [project instructions](mcp.md#project-instructions) for this run, in place of `CLAUDE.md` or `AGENTS.md` in the launch directory. A relative path resolves from the launch directory; a file that does not exist ends the run with exit status 1 | `agent.project_instructions.path` |
| `--no-project-instructions` | Load no project instructions file for this run, whatever the config says | false |
| `-log <path>` | Log file (empty to disable) | `~/.kvit-coder/logs/kvit-coder.log` (`%USERPROFILE%\.kvit-coder\logs\kvit-coder.log` on Windows) |
| `--json` | One JSON document on standard output instead of text: the answer and the turn's figures | false |
| `--structured` | End the turn with a structured report instead of prose (a validated JSON report; see `Report` in the tool list) | false |
| `--until-done` | End the turn only when the model calls `Finish`; a reply with no tool call, whatever it says, is answered by telling the model to go on (see [Ending only on Finish](#ending-only-on-finish)). Cannot be combined with `--structured` | false |
| `-s <name>` | Continue or create named session | - |
| `-c` | Continue the most recent session | - |
| `--compact` | Shorten the session's context now and exit without running a turn; needs `-s` or `-c` (see [compaction.md](compaction.md)) | false |
| `--focus <text>` | With `--compact`: what the summaries should concentrate on | - |
| `--yolo` | Read and write anywhere, and run anything that would have asked | false |
| `--sessions` | List sessions | - |
| `--session-show <name>` | Show session history | - |
| `--session-delete <name>` | Delete a session | - |
| `--version` | Show version info | - |

A `-p` turn, and so each turn in `kvit-coder-ui`, ends with the session's name
and title and the context in use. When the endpoint says what each request
costs, as OpenCode does, a line gives what the turn cost: its price at the
models' API rates, what was charged for it, and what paid. The two amounts are
one when they are the same, and the line is left out when neither is known:

```
Cost: $0.0123 at API prices, $0 charged (Go plan)
Cost: $1.26 charged (balance)
```

`--json` has the same in `stats.turn_cost`, with the fields `api_usd`,
`charged_usd`, `billing_source` and `allowance`. They mean what `apiUsd` and the
others do in [What a turn cost](#what-a-turn-cost), and are left out in the same
cases. `stats.total_cost_usd` is OpenRouter's figure, asked for with
[`llm.generation_stats`](configuration.md).

When the model is served on an OpenCode Go
subscription (a `base_url` of `https://opencode.ai/zen/go/v1`), a last line
gives the subscription's limits as they stand after the turn, asked of
OpenCode's `GET …/go/v1/usage`, with reset times in local time:

```
Plan: 5-hour 37% (resets 08:08) · weekly 1% (resets Sun 19:00) · monthly 21% (resets 25 Oct)
```

### How a turn ended

A `-p` run says how its turn ended twice: on the last line of standard error,
and in its exit status. A program that starts `kvit-coder` can read either to
decide what to do next, for example to go on in the same session (`-s` with the
same name) when the model stopped before the work was done.

The last line has the form `ended: <how>`, with more detail in brackets where
there is more to say:

```
ended: answer
ended: report (Finish)
ended: unfinished (no tool call after 3 nudges: says what it will do next)
ended: unfinished (no Finish call after 3 nudges: reads as an answer)
ended: tool-call-as-text (no tool call after 3 nudges: tool call written as text)
ended: budget (1000 iterations)
ended: failed (llm call failed: API error 401: ...)
```

| `<how>` | Meaning | Exit status |
|---|---|---|
| `answer` | The model replied without a tool call, and the reply reads as its answer | 0 |
| `report` | The model called the tool that ends the turn: `Report` under `--structured` (`ended: report`), `Finish` under `--until-done` (`ended: report (Finish)`) | 0 |
| `cancelled` | The turn was stopped by ctrl-c, a signal, or `session/cancel` | 0 |
| `timed-out` | The run's own time budget expired. No option sets such a budget now | 0 |
| `failed` | A model call failed, or the endpoint answered with nothing usable | 1 |
| `unfinished` | The model stopped making tool calls before the work was done, and kept stopping after being told to go on | 3 |
| `tool-call-as-text` | As `unfinished`, where the last reply held a tool call written out as text, which nothing runs | 3 |
| `budget` | `agent.max_tool_iterations` ran out while the model was still making tool calls | 3 |

A run that exits 1 without an `ended:` line failed before its turn began: a
config that cannot be read, a model that is not set up, a session that cannot
be opened. Exit status 2 is a flag the command does not know.

**Unfinished replies.** A reply with no tool call ends the turn. Before taking
it as the answer, kvit-coder checks whether the reply is one of these:

- it says what the model will do next and makes no call ("Scaffold validated.
  Now writing the report prose.", "The day's outline is mapped — digging into
  the time breakdowns next.");
- it holds a tool call written as text: function-call markup such as
  `<function_calls>` or `<invoke name=…>`, a chat-template header such as
  `to=functions.Shell`, or a JSON call naming one of the run's tools;
- it holds shell commands written out as plain lines among the model's own
  planning: at least two lines outside any code block that are commands
  (`head -c 2200 live.md`, `./build/hub.exe day frames --day 2026-12-08`),
  in a reply that also has words of a model planning its call, such as
  "emit", "proceed" or "final command". A command shown to the person in a
  code block does not count;
- it tells itself to make the call instead of making it: "Now output ONLY the
  tool call.", "Emit.", "emit now", "So include tool call.", "Proceed Read
  note-02.", "Now send tool." (one such sentence in a reply of up to 400
  characters, three in a longer one);
- it repeats the same few sentences over and over;
- the endpoint reports it cut off by the output limit or otherwise incomplete.

A reply longer than 400 characters is read for the next step by its last
sentence only. A shorter one is read sentence by sentence, so that "I'm
changing the Other box so typed text adds to your checked picks. Single-pick
questions keep the current either-or." counts by its first sentence; before
the last sentence, a sentence that only begins with a verb in -ing ("Assuming
no further work needed") does not count, and a reply in JSON is not read
this way. A short reply whose last sentence asks or is addressed to the person,
or with a sentence saying the model will stop ("I'll wait for your answer"),
is still an answer.

Before the last sentence is read, what can trail it is set aside: emoji, a
stray superscript digit, and words in another script than the reply, so that
"… now reading the detailed evidence for each block. یه لحظه." is read by its
English sentence. A reply of one short line with no sentence in it and nothing
closing it, and without "now" or "next", is taken as an answer whatever its
first word: it is a title, a commit subject or a label, such as "Pushing code
to GitHub", that a program asked for.

When it is, kvit-coder does not end the turn. It adds a short message from
itself to the conversation, in a `<system-reminder>` block, saying the reply
made no call and asking the model to make the next call, or to give its final
answer if the work is done. A warning line on standard error says so each time:

```
[warn] reply made no tool call (says what it will do next: Now writing the report prose.); telling the model to go on (1/3)
```

This happens up to `agent.unfinished_nudges` times in a row (3 unless the
config says otherwise; see [configuration.md](configuration.md#agent)), and the
count starts again after each reply that makes a tool call. When the model is
still not making calls after the last of them, the turn ends with `unfinished`
or `tool-call-as-text`. With `agent.unfinished_nudges: 0` it ends on the first
such reply, with the same ending.

The check reads the wording of the reply, so it can be wrong both ways. A reply
taken for unfinished that was the answer costs one more request, to which the
model answers with its answer again. A progress note worded unlike any of the
patterns is taken for the answer, as every reply without a call was before.

**Subagents still working.** When a reply would end the turn while subagents
started with `Subagent.start` are working, or before the model has read what a
finished one found, kvit-coder tells the model which, in a `<system-reminder>`,
and the turn goes on:

```
Your turn would end now, with subagents you have not heard from:
- sub1 (find auth flow): still running
- sub2 (list the callers): finished, its result not read
```

`Report` and `Finish`, which end a turn too, are refused with the same words. The
model can wait for the results or stop a subagent it does not need. It is told
at most twice in a row while subagents work and it does nothing about them, and
once of a finished one it did not read. After that the turn ends as it would
have, and the subagents still working are stopped. The tokens of subagents the
model never read are in the turn's figures all the same.

A stopped subagent may leave files half edited, so the warning says what each had
changed. The session's history gets it too, and the model is told at the start of
the next turn, so that it can check that work:

```
subagents still at work were stopped when the turn ended: fix auth flow (it had changed internal/auth/login.go, and run commands that may have changed others)
```

Files are those the subagent wrote with its editing tools, at most ten by name.
What a command changed is not known, so only that commands ran is said. The
result of `Subagent.kill` says the same, and so does the result of a subagent
that was killed, ran out of time or iterations, or was cut short with its turn.

**Where else the ending appears.** `--json` puts it in its document, as
`stats.ended` and `stats.ended_detail`, and prints no `ended:` line. Under
`kvit-coder-ui` the line is printed only for `unfinished`,
`tool-call-as-text` and `budget`. The session's history gets a notice for an
unfinished turn (`ended before the work was done: …`), as it does for a turn
that ran out of iterations or was cancelled. `kvit-coder acp` gives it in the
`session/prompt` answer's `_meta.kvit.ended` and `_meta.kvit.endedDetail`.

### A refused request

When the model's endpoint answers a request with an error status, the log
(`-log`) gets a `request refused` line with the status, the endpoint's
message, and what the request held without its content: each message in
order, with its role, the size of its text, its tool calls and its pictures.

```
{"level":"warn","msg":"request refused","status":400,"message":"The request contains invalid parameters. ...","sent":"10 messages, 2 images (374KB), 13KB of text: [0] system 5KB; [1] user 264B; [2] assistant 0B 4 calls 294B; [3] tool 189B; [4] tool 186B; ...; [7] user 136B + image 1568x882 203KB; ..."}
```

A refused request (status 400) that has pictures in it is sent again without
them. Each message that had a picture gets a line telling the model it was
not sent and why, and standard error says so:

```
[warn] request with 2 pictures refused (API error 400); sending it again without them, and telling the model
```

The session file keeps the pictures, so a later turn sends them again. A
refused request without pictures is retried as `server error, retrying`, then
`trying different approach`, and the turn ends `failed` when those run out.

The pictures a tool brings back, such as ReadImage's, go to the model as user
messages after the last tool result of the reply that asked for them. A
session written by kvit-coder 0.7.6 or earlier can have them straight after
their own tool's result; such a session is sent in the order above, which is
what opencode.ai's Responses endpoint requires: it refused a user message
between the results of one reply with "The request contains invalid
parameters" once two or more results followed it.

### Ending only on Finish

The check above reads the wording of a reply, so a stop worded unlike any of
its patterns still ends the turn as `answer`. For a job whose result is files,
where a program starts kvit-coder and looks at the files afterwards, the
wording does not matter, and `--until-done` takes it out of the decision: the
turn ends when the model says it is done by calling `Finish`, and not before.

```
kvit-coder -s write-up-20261208 --yolo --until-done -p "Read flow-prompt.md and produce the report for 2026-12-08."
```

In such a run:

- **The model has one more tool, `Finish`**, which takes one argument,
  `summary`: what it did, where the results are, and anything left undone and
  why. A call with an empty summary is refused with the reason, and the turn
  goes on.
- **The model is told at the start how the turn ends.** The system prompt's
  line about replies without a tool call becomes "Your turn ends only when you
  call Finish. A reply with no tool call does not end it: you are told to go
  on. Until the task is done, make a tool call in every reply: saying what you
  will do next does not do it." The tool's own section says to call Finish
  once, on its own, when the task is done or cannot be done, and that after
  four replies in a row without a call the turn is recorded as stopped (the
  number follows `agent.unfinished_nudges`).
- **A reply with no tool call never ends the turn**, whatever it says,
  including a reply that reads as a finished answer. kvit-coder adds this
  message and sends the conversation again:

  ```
  <system-reminder>
  Your last reply made no tool call, so nothing ran. This turn ends only when you call Finish; a reply without a tool call does not end it. If the task is not done, make the next tool call now. If it is done, call Finish with your summary.
  </system-reminder>
  ```

  When the reply held a call written as text, or was cut off, the first
  sentence says so instead. A warning line on standard error says each time:

  ```
  [warn] reply made no tool call (reads as an answer: Done — the report is written.); telling the model to go on or call Finish (1/3)
  ```

- **It does this up to `agent.unfinished_nudges` times in a row** (3 unless
  the config says otherwise), and the count starts again after each reply that
  makes a tool call. When the model is still not calling tools after the last
  of them, the turn ends `unfinished` (or `tool-call-as-text` when the last
  reply held a call written as text), exit status 3:
  `ended: unfinished (no Finish call after 3 nudges: reads as an answer)`.
- **A `Finish` call ends the turn** `report`, exit status 0, with the last
  line `ended: report (Finish)`. The summary is printed where an answer is
  printed: on standard output, alone under `-pq`, and as the answer in the
  `--json` document.
- The other endings are as in any run: `budget` (exit 3), `failed` (exit 1),
  `cancelled` (exit 0).

`--until-done` cannot be combined with `--structured`, whose `Report` tool
also ends the turn; given both, kvit-coder prints why and exits with status 2
before starting the turn. It is not a config key: `kvit-coder-ui` runs its
turns from the same config file, and a person reading the answer has no use
for it.

To go on after exit status 3, start the same session again with the same flag,
for example `kvit-coder -s write-up-20261208 --yolo --until-done -p "Go on."`.
The session has the whole conversation and a notice that the last turn ended
before the work was done. Pass `--until-done` on every turn of such a session:
a turn without it has no `Finish` tool and another system prompt, so the model
is told something else about how its turn ends, and the first request after
the switch is not served from the endpoint's prompt cache.

### kvit-coder acp

`kvit-coder acp [-config <path>] [-log <path>]` runs the agent for an editor or
another program that speaks the Agent Client Protocol, version 1: JSON-RPC
messages, one per line, on standard input and standard output. Nothing else is
written to standard output. What a `-p` run prints for a person goes to
standard error, and a command the model runs reads nothing from standard input
and writes its output into its tool result.

- Sessions are kvit-coder sessions, and a session's id is its name.
  `session/new` names one whose workspace is the `cwd` the client sends;
  `session/resume` reopens one; `session/load` reopens it and first sends its
  history as updates; `session/list` gives the sessions whose workspace is the
  directory asked about; `session/close` stops its prompt if one runs.
- A session made by `session/new` is written to `~/.kvit-coder/sessions` at its
  first `session/prompt`. Until then nothing is on disk, so a client may open a
  session only to read its settings, change them with
  `session/set_config_option`, and end the process: nothing is left behind, the
  session is not in `session/list`, and a `session/load` of it answers that
  there is no such session. The `initialize` answer says so with
  `"_meta": {"sessionsWrittenAtFirstPrompt": true}` beside `protocolVersion`;
  versions without the key wrote the session at `session/new`.
- Each session has a `model` setting (category `model`) and, for a model with
  effort levels, an `effort` setting (category `thought_level`), the model's
  effort menu. `session/set_config_option` changes them as `--model` and
  `--effort` change them, and its answer gives both settings again.
- The `model` setting offers the model rows (the config's `models:` and
  `~/.kvit-coder/models.yaml`), each by its id. It also offers the chat models
  each hosted provider serves (OpenCode Zen and OpenCode Go) when the
  provider's key is saved in `~/.kvit-coder/credentials.json` or set in its
  environment variable: the models `:setup` would let you tick, less those
  marked deprecated on models.dev and those a row already sends to that
  provider. An offered model's value is the id its row would get from `:setup`
  (`deepseek-v4.1-flash-go`) and its name the row's name ("DeepSeek V4.1 Flash
  (Go)"), so a value a client keeps names the same model once the row exists.
  When there are offered models, the choices are groups
  (`SessionConfigSelectGroup`, `{"group", "name", "options"}`): first the rows,
  group `rows` named "Your models", then one group per provider with models to
  offer, its id the provider's short key (`zen`, `go`) and its name the
  provider's ("OpenCode Go"). With none, the choices are the rows as a plain
  list, as in versions before groups. Local servers and endpoints added in
  `:setup` as "Other endpoint" are offered only as rows.
- Every model choice, row or offered, has its effort levels in `_meta`:
  `"_meta": {"efforts": [{"value": "low", "name": "low"}, …],
  "defaultEffort": "high"}`, the values and names the `effort` setting would
  list once the model is chosen, in its order, and the one it starts on. A
  model without effort levels has no `_meta`.
- When a hosted provider has no key, the `model` setting itself names it:
  `"_meta": {"providersWithoutKey": [{"name": "OpenCode Zen", "key": "zen",
  "keyEnv": "OPENCODE_API_KEY"}]}`, so a client can say why that provider's
  models are missing. `key` is the provider's short key, which
  [`kvit-coder auth login --provider`](#kvit-coder-auth) takes to sign in to
  it. The `_meta` key is absent when every hosted provider has a key.
- Choosing an offered model with `session/set_config_option` adds its row to
  `~/.kvit-coder/models.yaml`, as ticking it in `:setup` and saving would, and
  puts the session on it; the answer lists it among the rows. A model
  models.dev does not describe is first sent one short test request, which
  also finds the protocol it is served over, and when it does not answer the
  request fails with the reason and nothing is added. The same id given as
  `-m` to a `-p` turn adds the row the same way, and `kvit-coder auth status -m`
  and `auth login -m` use the offered model's provider and key without adding
  it.
- What the providers serve is read from copies in `~/.kvit-coder/cache`: each
  provider's `GET /models` answer in `<key>-models.json` (`go-models.json`)
  beside the models.dev catalog, `models-dev.json`, each kept for a day. So
  `session/new`, `session/resume` and `session/load` answer without waiting on
  the network: with copies a day old they answer from them, and with none they
  offer the rows alone. Either way the process then fetches the copies again in
  the background, once, for the next session to offer; a process whose client
  goes away gives a fetch still running up to 30 seconds to finish. A
  `session/set_config_option` or `-m` naming an id the copies do not have
  fetches them first when they are old or missing.
- Each `session/prompt` is one turn, set up as a `-p` turn is. Its steps arrive
  as `session/update` notifications: the model's text and reasoning, each tool
  call with its kind, file and arguments, its result (with a diff when it
  changed a file), the session's title, and the context in use with
  the session's cost so far. When the model is served on an OpenCode Go
  subscription (a `base_url` of `https://opencode.ai/zen/go/v1`), that last
  `usage_update` also has the subscription's limits as they stand after the
  turn, read from OpenCode's `GET …/go/v1/usage`, in
  `_meta.kvit.planUsage`: one object per window, `five_hour`, `seven_day` and
  `monthly`, each with `utilization` (0 to 1), `resetsAt`, `status`
  (`allowed` or `rejected`) and `at`, the time kvit-coder read it, in UTC to
  the millisecond. What the turn itself cost is in the same update, described
  [below](#what-a-turn-cost). The answer gives `end_turn`, `max_turn_requests`
  when the iteration budget ran out, or `cancelled` after `session/cancel`; a
  turn that failed is answered with an error giving the reason. Its
  `_meta.kvit.ended` and `_meta.kvit.endedDetail` say how the turn ended in the
  words of [a `-p` run's last line](#how-a-turn-ended), which tells a turn whose
  model stopped before the work was done from one that answered.
- A prompt may have `image` blocks (`promptCapabilities.image` is declared).
  When a block has a `uri` whose path the prompt's text names, as
  `![pasted image|320](/home/me/shot.png)` names the block with
  `uri` `file:///home/me/shot.png`, the model is sent that picture right
  after the line of the text that first names the path, so a message written
  as a picture, a paragraph about it, the next picture and a paragraph about
  that one reaches the model in that order. A picture whose path the text does
  not name, or whose block has no `uri`, follows the text. The session keeps
  each picture's path, so a resumed session sends its pictures in the same
  places.
- A command `Shell.start` runs in the background is announced with an
  `async_task_spawned` update, and its end with `async_task_state_update`
  (`completed`, `failed` or `stopped`). When `Shell.start` was called through
  `Batch` or a tool group, `toolCallId` is the id of that call, and several
  commands can have the same one. A command `Observe.add` repeats is not
  announced, since it runs until it is killed. When a command ends by itself, the end is
  reported once the model has been told of it. If the prompt has been answered by
  then, or is on its last request, the model is woken: it goes on in the same
  session, its messages arrive as updates outside any prompt, and the command's
  end is reported after everything that pass sent. So a client that waits for
  its commands before it closes the session has the model's reply to each. A
  turn that was cancelled or failed wakes nothing for a command that ended
  during it; the model is told at the next prompt.
- A shell command that needs permission, a path outside the workspace, and a
  Model Context Protocol tool not yet allowed are asked about with
  `session/request_permission`, offering "Allow once", "Allow for this
  session" and "Refuse". The answers that would write a permanent grant are
  not offered.
- When the client declares `_meta.kvit.subagentWork` in `initialize`, it is told
  what each subagent does: the child's messages and calls as the turn's are
  reported, each update with the call that started it in
  `_meta.kvit.parentToolCallId`, and a `kvit_subagent_update` with that call's
  `toolCallId`, `state` (`running`, `completed`, `failed` or `stopped`), `tokens`
  and `elapsedMs` at the child's start, after each of its requests and at its
  end, the last with `report`. When the child was stopped before it had finished,
  `report` begins with what it had changed. A child started through `Batch` is not reported,
  since no call the client knows stands for it.
- When the client declares `elicitation.form` in `initialize`, the `Question`
  tool puts each call's questions to it as one `elicitation/create` form, a
  field per question (`q01`, `q02`, …): a choice for a question with options,
  several choices for one that takes several, text otherwise, and beside each
  choice a `<field>_other` text field for an answer in the person's own words.
  It waits for the answer with no time limit. `decline` tells the model the
  person chose not to answer, and `cancel` is taken as the turn being stopped.
  A client that shows no forms gets the behaviour with no terminal: the
  question waits `tools.question.timeout` seconds in the session's inbox.
- `_meta.systemPrompt` on `session/new`, `session/resume` or `session/load`,
  a string or an object with `append`, is added to the system prompt as
  `-agent-file` is. `_meta.kvit.policy` holds what the session may touch:
  `readable` and `writable` roots, `denied` paths (each with `read` and
  `write`), and `shell`. It replaces the config's path lists for that session,
  refuses any path outside them, makes the workspace read-only unless a
  writable root covers it, and switches off the editing tools when nothing is
  writable and the shell and background process tools when `shell` is false.
- `_meta.kvit.askNext: true` on `session/new`, `session/resume` or
  `session/load` asks for every turn that did work to end with a question
  about what to do next, for a client that shows such a question as buttons.
  When the model replies with no tool call, the reply reads as its answer
  ([How a turn ended](#how-a-turn-ended)), and since the turn began or since
  the last question in it the model wrote a file or ran a `Shell` or
  `Shell.start` command that does more than look (anything but programs such
  as `cat`, `ls`, `grep`, `rg`, `find` without `-delete` or `-exec`, and
  `git status`, `log`, `diff` or `show`), the reply stays as it was sent and
  the model is told, in a `<system-reminder>`, to ask now with its tool for
  asking questions: two to four next steps and one that stops there. A
  question through `Question` or through `ask_user` on the client's MCP
  server named `kvit-works`, or a reply with a line beginning `No follow-up`,
  owes nothing more. After two reminders with no question between them the
  turn ends on the reply, as it would without the key. Each reminder is
  logged (`reply ended a turn that did work without asking what to do next`),
  and a reloaded session does not show it as something the person said.
  With the key the system prompt and the `Question` tool's description say
  that such a question is not asking permission; without it nothing changes.

#### What a turn cost

OpenCode says in each reply what the request cost
([its documentation](https://opencode.ai/docs/console/api/inference/#cost)).
kvit-coder adds that up over the turn and sends it in `usage_update`, under
`_meta.kvit.turnCost`:

```json
{"apiUsd": 1.25, "chargedUsd": 0, "billingSource": "go", "allowance": 0.12}
```

| Field | Meaning |
|---|---|
| `apiUsd` | The price of the turn's requests at the models' API rates, in US dollars (OpenCode's `list_cost`), whoever paid |
| `chargedUsd` | What was charged for them, in US dollars (`cost`). `0` for requests a Go subscription covers |
| `billingSource` | What paid: `free`, `balance`, `go`, `go-plus` or `byok` (your own provider key), or `mixed` when the requests differ |
| `allowance` | Go only: how much of the plan's monthly allowance they used, in dollars of the plan's monthly limit. This is neither a share from 0 to 1 nor an API price: each model has a monthly limit of its own, so the same dollar of usage takes more of the allowance on one model than on another. Left out when `billingSource` is `mixed` |

- It covers one turn: every request made for the prompt, once each, with those
  of subagents, compaction and the session's title. A pass that a background
  process wakes after the prompt was answered adds to the same turn.
- It is sent just before a question is put to the person (a `Question` form, a
  permission request, or a call of `ask_user` on the client's MCP server named
  `kvit-works`), again if a subagent's request changes it while the question
  waits, and when the turn ends, failed or not. Each one replaces the one
  before it.
- A field is left out when it is not known for every request, and is never the
  sum of some. An empty object says that nothing is known, whatever was sent
  before. That is so while a request is under way, once one was cancelled or
  broke off after the endpoint took it, and when a reply gave no price. A
  request the endpoint refused with an error status is taken as free.
  `chargedUsd` is also left out when OpenCode only estimates what your own
  provider will charge (`estimated`).
- A subagent still running in the background when the turn ends is stopped, after
  the model was reminded of it (see [How a turn ended](#how-a-turn-ended)). The
  request it is waiting on has up to 20 seconds to be answered, so that its cost
  is known; after that, and at once when the turn was cancelled, it is broken
  off.
- A model served from this machine or a private network address has no API
  price, so its requests are left out of the sum, unless that server gives
  prices itself.
- An endpoint that does not give costs this way has no `turnCost`. The `cost`
  field of `usage_update`, the session's cost so far, is still what OpenRouter
  reports with [`llm.generation_stats`](configuration.md) on, and does not
  include what OpenCode charged.

### kvit-coder auth

`kvit-coder auth status [--json] [-config <path>] [-m <model> | --provider <key>]`
says whether the provider of the model a turn would use accepts its key now.
It sends one request that needs the key, `GET …/models`, and runs no turn. It
exits 0 whether or not the key works; with `--json` it prints one object with
the fields of `claude auth status --json` (`loggedIn`, `authMethod`,
`provider`, `email`, `subscriptionType`, `loginExpiresAt`, `reason`) and
`model`.

`kvit-coder auth login [-config <path>] [-m <model> | --provider <key>]` asks
for that provider's key, checks it with the same request, and saves it in
`~/.kvit-coder/credentials.json` under the variable the model reads its key
from, as kvit-coder-ui's `:keys` does. A key the provider refuses is not saved.
At a terminal the key is read without being shown; otherwise one line is read
from standard input.

- `-m` names the model as `-m` does for a turn, an
  [offered model](#kvit-coder-acp) included, whose row is not added.
- `--provider` names a hosted provider by its short key, `go` (OpenCode Go)
  or `zen` (OpenCode Zen), for a provider none of whose models is set up yet.
  The key is checked against that provider and saved under its variable
  (`OPENCODE_API_KEY`), no configuration file is needed, and `model` is empty.
  Any other value, and `--provider` together with `-m`, is a usage error:
  exit status 2 and the keys it takes on standard error.

### kvit-coder models

`kvit-coder models [--json] [--refresh] [-config <path>]` lists every chat
model each hosted provider serves (OpenCode Zen and OpenCode Go), whether or
not the provider has a key and whether or not the model is a row of `models:`
or `models.yaml` yet. The `model` setting of [`kvit-coder acp`](#kvit-coder-acp)
offers only providers with a key; this is for choosing what to add or which
provider to sign in to. It runs no turn and makes no session. Without `--json`
it prints a line per model for a person, with `*` on the rows. Models that are
not for chat, such as embedding, transcription and image models, are left out,
as they are in [`:setup`](#setting-up-models) and in the `model` setting.

With `--json` it prints one object on one line, shown here spread out:

```json
{"providers": [
  {"name": "OpenCode Zen", "key": "zen", "keyEnv": "OPENCODE_API_KEY", "hasKey": false,
   "models": [
     {"id": "glm-5.3-zen", "model": "glm-5.3", "name": "GLM-5.3 (Zen)", "row": false,
      "efforts": [{"value": "low", "name": "low"}, {"value": "high", "name": "high"}],
      "defaultEffort": "high"}],
   "unusable": [
     {"model": "gemini-4-argon", "name": "Gemini 4 Argon (Zen)",
      "reason": "uses Google's Gemini protocol, which kvit-coder does not speak"}]}
]}
```

| Field of a provider | Meaning |
|---|---|
| `name` | The provider's name |
| `key` | Its short key, which [`kvit-coder auth login --provider`](#kvit-coder-auth) takes |
| `keyEnv` | The variable its API key is saved under or read from |
| `hasKey` | Whether a key is saved or set now. It is not checked with the provider; `kvit-coder auth status --provider <key>` does that |
| `models` | The models kvit-coder can be put on, `[]` when there are none |
| `unusable` | The chat models it cannot be put on, each with `model`, `name` and `reason`: one served over a protocol kvit-coder does not speak, or marked deprecated on models.dev. Absent when there are none |
| `error` | Why the provider's list could not be fetched just now. `models` is then its older copy, or what models.dev lists for the provider. Absent otherwise |

| Field of a model | Meaning |
|---|---|
| `id` | What `-m` and the `model` setting of `kvit-coder acp` take: the id of the row that sends this model to this provider, the first if there are several, or the id its row would get |
| `model` | The provider's own id for the model |
| `name` | The name the `model` setting shows |
| `row` | Whether it is a row already |
| `efforts`, `defaultEffort` | Its effort levels and the one it starts on, as in the `_meta` of a `model` setting's choice. Absent for a model without effort levels |

Providers come in the order `:setup` lists them, and a provider's models in the
order of their ids. Local servers and endpoints added in `:setup` as "Other
endpoint" are not listed: kvit-coder keeps no list of what they serve.

- The lists are read from the copies in `~/.kvit-coder/cache` that
  `kvit-coder acp` uses, so with copies less than a day old nothing is sent.
  Copies older than that or missing are fetched first, and `--refresh` fetches
  all of them whatever their age.
- A provider answers a request for its list without a key, but the answer can
  differ from the one an account gets: OpenCode Zen's is longer. So a list
  fetched without a key is kept in `<key>-models-nokey.json`, which
  `kvit-coder acp` does not read, and the account's own list is fetched by the
  first run after signing in.
- With no configuration file, as on a new install, only the rows in
  `~/.kvit-coder/models.yaml` count as rows.
- The exit status is 0 when the list was printed; 1 when the configuration
  could not be read, or when no provider's models could be fetched and there
  is no earlier copy; and 2 for a flag or argument the command does not take.
  Standard error says why, and also names each fetch that failed when the list
  was printed all the same.

### kvit-coder decide

`kvit-coder decide [--base-url <url>]` sends one request to a decision model of
the OpenCode Go subscription and prints the answer. A decision model, such as
`jev-1.16`, answers typed questions about a text (yes or no, a choice, a score)
with probabilities instead of writing a reply. The command lets another program
ask one without reading the person's key. It runs no turn and makes no session.

It reads the JSON request from standard input and sends it unchanged:

```bash
kvit-coder decide <<'JSON'
{"model": "jev-1.16",
 "state": {"task": "Fix a typo in the README"},
 "questions": {"difficulty": {"type": "score",
   "instructions": "How much work is this for a coding agent?",
   "criteria": ["An edit in one known place", "A change across several parts"]}}}
JSON
```

The answer is printed as it came, on one line and without a newline after it;
it is spread out here:

```json
{"model": "jev-1.16",
 "answers": {"difficulty": {"type": "score", "score": 0, "confidence": 1,
   "legend": {"0": "An edit in one known place", "1": "A change across several parts"},
   "probabilities": {"0": 1, "1": 0}}},
 "usage": {"input_tokens": 315, "output_tokens": 17, "cost": 0,
   "opencode": {"billing_source": "go", "list_cost": 0.00000662, "allowance": 0.00003969,
     "tokens": {"input": 315, "output": 17, "reasoning": 0, "cache_read": 0,
       "cache_write_5m": 0, "cache_write_1h": 0}}}}
```

`usage.opencode.allowance` is how much the request counted against the plan's
limits. OpenCode describes the questions on its
[Zen page](https://opencode.ai/docs/zen); the decision models of the plan are
the entries of `https://opencode.ai/zen/go/v1/models` whose `type` is
`decision`.

- The request goes to `https://opencode.ai/inference/go/systemone/v1/systemone`.
  `--base-url` replaces the part before the final `/systemone`. The key goes to
  whatever address it names.
- The key is the one saved or set as `OPENCODE_API_KEY`, which
  [`kvit-coder auth login --provider go`](#kvit-coder-auth) saves. No
  configuration file is needed or read.
- It makes one attempt, of at most 10 seconds, and does not follow a redirect.
- Neither the request nor the answer is written to a log or any other file.
- The exit status is 0 when an answer was printed; 1 when there is none, with
  one line on standard error giving the HTTP status and OpenCode's message
  (`kvit-coder decide: HTTP 429: …`) or saying what else was wrong, such as a
  missing key; and 2 for a flag or argument the command does not take.

### kvit-coder update

`kvit-coder update` (or `kc update`) installs the newest release over the
kvit-coder it is run as, and over the kvit-coder-ui beside it, when that
release is newer than the running build. It does what kvit-coder-ui's
`:update --apply` does, without the front end, so another program can run it.

- `kvit-coder update` reads the newest release through GitHub's
  `/releases/latest` redirect. When it is newer, it downloads the release's
  archive for this platform, checks it against the release's `checksums.txt`,
  and replaces kvit-coder and kvit-coder-ui with the programs in it, and the
  short names kc and kcu with them. A symlink, such as the ones
  `scripts/install.sh` makes, is followed to the file behind it. An install
  with no kvit-coder-ui beside the agent gets the agent alone.
- `kvit-coder update <tag>` installs that release instead, newer or older
  (`v0.7.7` or `0.7.7`).
- `kvit-coder update --check` says whether a newer release exists and installs
  nothing. With `--json` it prints
  `{"current":"0.7.6","latest":"v0.7.7","available":true}`.

It asks nothing and reads nothing from standard input, so it can be run with
standard input closed. A kvit-coder program that is already running, such as a
`kvit-coder acp`, keeps running the build it started with, and its next start
runs the new one. On unix each file is replaced by renaming a complete copy
over it. On Windows a running `.exe` cannot be overwritten, so each file is
renamed to `.old` and the new one takes its name; every start of either
program removes the `.old` files that no process runs from any more.

A caller reads the exit status and the last line:

| Outcome | Exit status | Last line |
|---|---|---|
| Installed now | 0 | standard output: `Updated from v0.7.6 to v0.7.7.`, or `Installed v0.7.5 in place of the newer v0.7.7.` for an older tag |
| Already the newest | 0 | standard output: `Already up to date: v0.7.7 is the newest release.` |
| The build is newer than the newest release | 0 | standard output: `This build (v0.7.7-4-gabc1234) is ahead of the newest release, v0.7.7; nothing was installed.` |
| Not installed | 1 | standard error: one sentence saying why |
| A mistyped command | 2 | the usage, on standard error |

It exits 1 when GitHub cannot be reached; when the archive does not match
`checksums.txt`; when the release has no archive for this platform; when a
folder the programs are in cannot be written, which it finds out before
downloading anything; when the download does not finish within 4 minutes 30
seconds; and for a build with no version of its own (`dev`, from a plain
`go build`), which cannot tell whether a release is newer and asks for
`kvit-coder update <tag>`. On Windows it also exits 1 when the new files were
verified but could not take the running files' names: they stay beside them
as `.new`, the lines before the last give the `move /Y` commands that finish
the job, and running `kvit-coder update` again installs them.

The [`updates`](configuration.md#updates) keys and `KVIT_NO_UPDATE_CHECK`
govern kvit-coder-ui's automatic check only. `kvit-coder update` is run on
purpose and does not read them.

## kvit-coder-ui

| Flag | Description | Default |
|------|-------------|---------|
| `-config <path>` | Config file path | first found (see [Configure](#configure)) |
| `-agent-path <path>` | Path to kvit-coder binary | auto-detected |
| `-s <name>` | Continue or create named session | - |
| `-c` | Continue the most recent session | - |
| `--yolo` | Read and write anywhere, and run anything that would have asked (passed to each turn) | false |
| `--structured` | End each turn with a structured report, drawn as a card at the prompt (`--structured=false` for prose) | true |
| `-setup` | Open [`:setup`](#setting-up-models) before the first prompt, to add models or turn on web search | false |

`:compact [focus]` shortens the current session's context now, without
running a turn: it starts `kvit-coder --compact` with the model and endpoint the
session is using, and with `--focus` when words follow the command. Finished
turns are reduced to what was asked and the answer they ended with, the oldest
of them are summarized by the model, and the next turn sends the shorter
context. A session also compacts by itself as it nears the model's window,
unless `compaction.auto` is off; see [compaction.md](compaction.md).

#### Setting up models

`:setup` adds models without editing a file. It lists the providers
kvit-coder-ui knows: OpenCode Zen, OpenCode Go, a local server (llama.cpp,
vLLM, Ollama or LM Studio), and any other endpoint that speaks chat
completions, responses or messages. After you pick one it goes through four
steps:

1. **The key.** It asks for the provider's API key, unless the environment
   variable the key is read from (`OPENCODE_API_KEY` for both OpenCode
   gateways) is set or a key is already saved under that name. For a local
   server it asks for the address instead, and for another endpoint its name,
   address and key variable.
2. **The model list.** It asks the endpoint which models it serves
   (`GET /models`). For OpenCode it also fetches the
   [models.dev](https://models.dev) catalog, kept for a day in
   `~/.kvit-coder/cache/models-dev.json`, which says each model's protocol,
   context size, effort levels and price, and it keeps the list beside it
   (`go-models.json`, `zen-models.json`), where
   [`kvit-coder acp`](#kvit-coder-acp) reads what each provider offers. Models
   the endpoint says are for something other than chat are left out, with a
   line saying how many: embedding, transcription, speech, live-audio, image,
   video and decision models. Choosing "Other endpoint" does the same when the
   endpoint gives its models a type.
3. **Choosing.** The list shows those details beside each model. Space ticks
   models, Enter goes on, and typing filters the list.
4. **Checking.** It shows the rows it will save, which can be changed first
   (effort levels, context size, name, profile, protocol), and can send each
   model one short test request before saving. The test is the first choice
   when models.dev does not describe a model: when the endpoint refuses the
   protocol the row guessed, the other two are tried, and the one that answers
   is kept.

Saving writes the rows to `~/.kvit-coder/models.yaml` and a key you typed to
`~/.kvit-coder/credentials.json`, which only you can read, then switches to the
first new model. `config.yaml` is never written. Both files, and how they
combine with `config.yaml`, are described in
[configuration.md](configuration.md#models-and-keys-saved-beside-the-config).

Below the providers, `:setup` lists **web search**, which shows whether the
agent may search the web (`Web.search`, through the Brave Search API) and read
pages (`Web.fetch`), and switches each on or off. Turning search on asks for a
Brave Search API key when none is found, and opens the page that issues them;
the key goes to `credentials.json` and page fetch is turned on with search,
because a search result is only a title, an address and a sentence or two. The
switches are saved to `~/.kvit-coder/tools.yaml` and apply from the next
prompt. A switch that `config.yaml` sets itself is shown as set there and
cannot be changed from kvit-coder-ui. See
[web search and page fetch](configuration.md#web-search-and-page-fetch).

kvit-coder-ui opens `:setup` by itself when no model is configured, and once a
model is saved there it asks whether to turn on web search too. When the
starting model reads its key from a variable that is not set and has no saved
key, it offers to save one; a model at an address on this machine is not asked
about, because a local server rarely needs a key.

`:models` (`:model` works too) lists every model with its protocol, context size and the file it
came from. Enter switches to one, and when that model has more than one effort
level a second list offers its efforts right away (Esc keeps the default; `:eN`
or `:e <level>` changes it later). Delete removes one that `:setup` added
(a model written in `config.yaml` is removed there).

`:m <name>` switches without the list. It takes a model's `id`, `name` or
`model`, or any part that only one model has, and an optional effort:
`:m deepseek` or `:m deepseek-v4.1-flash-go:high`. When several models match,
it lists them and changes nothing. `:m1`, `:m2`, ... switch by position, which
depends on the models set up on that machine and their order, so the same
number can mean different models on two machines.

`:keys` lists each
variable the models and web search read a key from and where its value comes
from: the environment, a saved key (shown as `sk-ab…wxyz`), or nowhere. It
saves or forgets a key, and after the web search key is entered while search
is off it offers to turn search on. A saved key is used before an exported
variable of the same name, so a key saved here replaces an older one left in a
shell profile; forgetting the saved key makes the variable's value the one
used again.

kvit-coder-ui remembers the model and effort you last chose in
`~/.kvit-coder/kcu-state.json` and starts on them next time, ahead of
`default_model`; `-m` comes before both. The headless agent does not read that
file and starts on `default_model`.

#### Update commands

At most once a day the front end asks GitHub for the latest release and
prints one line when a newer one exists (`:version` shows the current build,
the agent it spawns, and the newest known release). `:update` installs the
latest release straight away and then starts it in the same window, on the
same session, model and effort; `:update --check` only reports it, and
`:update <tag>` installs a specific release; an older one is a downgrade and
asks first unless `--apply` is given. When the release is already installed
but the window still runs an older build (another window updated first),
`:update` starts the installed one without downloading it again. With images
staged for the next turn the window is not restarted, since they would be
lost; quit and start it again once they are sent. On Windows the old window
stays in memory, idle, until the new one ends. See
[`updates`](configuration.md#updates) for the check interval and opt-outs.
Outside the front end, [`kvit-coder update`](#kvit-coder-update) does the same.

#### Window title

While it runs, `kvit-coder-ui` keeps the terminal's window title — which a
tabbed terminal such as VS Code's shows as the tab label — saying what is
happening, so a window that is not on screen still tells you whether it needs
you:

| Title | State |
|---|---|
| `⏳ <session title>` | a turn is running |
| `💬 <session title>` | the turn has stopped to ask you something and is waiting for the answer: a [`Question`](#questions), a path or MCP confirmation, or the pause prompt |
| `💤 <session title>` | nothing is running and the composer is open |

The session title is the short summary of the first prompt that `--sessions`
lists; until the first turn has produced one the session's directory name
stands in.

The front end sets the title around each turn. The `💬` state is set by the
agent process itself, because the front end is blocked waiting for the turn to
finish and cannot see that it has stopped to ask something; the agent hands
the title back when the answer arrives. A headless `kvit-coder` run never
touches the title — there is no long-lived process to put it back afterwards.

The terminal has to be willing to take a title from the program running in it.
Most of them already are — Windows Terminal, iTerm2, GNOME Terminal, Alacritty
and Kitty need nothing — but two need a setting:

**VS Code** labels each terminal tab with the shell's name and ignores the
title the program set, until you tell it otherwise. Open the command palette
(`Ctrl+Shift+P`), run *Preferences: Open User Settings (JSON)*, and add:

```json
"terminal.integrated.tabs.title": "${sequence}"
```

`${sequence}` means "the title the running program set". You can combine it
with the others to keep a fallback for terminals running something that sets no
title: `${process}` is the shell's name (what the default shows), and
`${separator}` is a dash that appears only when there is something on both
sides of it, so `"${sequence}${separator}${process}"` gives you the agent's
title when there is one and the shell's name when there is not.

When VS Code is connected to a container, an SSH host or WSL, this one belongs
in the *local* settings file rather than the remote one, because the tab is
drawn by the window on your own machine. That is what *Open User Settings
(JSON)* gives you by default; on Windows the file is at
`%APPDATA%\Code\User\settings.json`, and from inside WSL the same file is
`/mnt/c/Users/<you>/AppData/Roaming/Code/User/settings.json`.

**tmux** needs `set -g set-titles on` in `~/.tmux.conf` before it passes a
title through to the terminal around it.

All three icons are configurable and the whole thing can be turned off; see
[`ui`](#ui) below. Nothing is written when output is redirected, and
`KVIT_CODER_NO_TITLE=1` in the environment turns it off without a config edit.
