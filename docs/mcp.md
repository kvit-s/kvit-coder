# External tools, project instructions and the agent file

Three ways to change what the model is given without changing the program: tools
from Model Context Protocol servers, per-project instructions read from a file
in the workspace, and the agent file that carries a session's task description.


kvit-coder can act as a [Model Context Protocol](https://modelcontextprotocol.io) (MCP) client: it connects to external tool servers, asks each one what tools it offers, and surfaces every tool to the model as if it were built in. This gives the agent access to the existing MCP ecosystem (filesystem, git, GitHub, Postgres, web fetch, Playwright, and more) without a bespoke integration for each.

Discovered tools are namespaced `mcp.<server>.<tool>` (e.g. `mcp.git.git_status`) and flow through the normal agent loop, loop detection, and prompt generation. The feature is **disabled by default** and zero-cost when unused.

```yaml
mcp:
  enabled: true
  startup_timeout: 20        # seconds to connect + list tools, per server
  call_timeout: 120          # seconds a call may go without reply or progress (overridable per server)
  confirm: "ask_once"        # block | ask_once | ask_always | trust
  sanitize_schemas: false    # flatten $ref/oneOf/allOf for strict tool-calling templates
  servers:
    - name: "git"            # namespaces tools as mcp.git.<tool>; must be unique
      enabled: true
      transport: "stdio"     # stdio (subprocess) | http (streamable HTTP)
      command: "uvx"
      args: ["mcp-server-git", "--repository", "."]
      env: ["KEY=VALUE"]     # appended to inherited env (supports ${VAR})
    - name: "fetch"
      enabled: true
      transport: "http"
      url: "http://127.0.0.1:9000/mcp"
      headers: ["Authorization=Bearer ${FETCH_TOKEN}"]   # supports ${VAR}
      call_timeout: 60       # per-server override
      confirm: "trust"       # per-server override
      tools:
        allow: []            # raw tool-name allowlist (empty = all)
        deny: ["dangerous_tool"]
```

| Group key | Description |
|-----------|-------------|
| `enabled` | Master toggle for the MCP client |
| `startup_timeout` | Per-server connect + `tools/list` deadline, seconds (default 20) |
| `call_timeout` | Seconds a tool call may go without a reply or a progress notification from its server before it is given up on (default 120) |
| `confirm` | Default trust policy (see below); default `ask_once` |
| `sanitize_schemas` | Strip JSON Schema constructs (`$ref`, `oneOf`, `allOf`, …) some grammar-constrained templates reject (default false) |

| Server key | Description |
|------------|-------------|
| `name` | Unique server name; namespaces its tools |
| `enabled` | Opt this server in (default false) |
| `transport` | `stdio` (default) or `http` |
| `command` / `args` / `env` | stdio: executable, arguments, extra `KEY=VALUE` env (appended to inherited; `${VAR}` expanded) |
| `cwd` | stdio: subprocess working directory; empty defaults to the workspace root, a relative path resolves against it. Set this for servers that index their own working directory. |
| `url` / `headers` | http: endpoint and extra `Key=Value` request headers (`${VAR}` expanded) |
| `call_timeout` / `confirm` | Optional per-server overrides of the group defaults |
| `tools.allow` / `tools.deny` | Optional raw tool-name filters (allow first, then deny) |

**Trust model.** MCP tools run in a separate process and bypass workspace path safety entirely — enabling a server grants the model whatever that server can do. The `confirm` policy is the gate:

- `block` — refuse every call (load a server for inspection only)
- `ask_once` — prompt once per distinct tool name, then remember for the session
- `ask_always` — prompt before every call
- `trust` — never prompt

In a headless run with no controlling terminal, `ask_*` falls back to `block` rather than hanging — use `confirm: trust` for trusted servers there.

**Server instructions.** A server can send instructions with its `initialize` result: how its tools fit together, what to call first, what to avoid. kvit-coder passes them to the model, in one of two places:

- A server the model sees directly is started at the beginning of every turn, so its instructions are current. They are added to the system prompt under "Instructions from MCP servers", one subsection per server, in server-name order.
- A server behind a tool group (`tool_groups:`) is not started until one of its tools runs. Its instructions are saved with its cached tool list in `~/.kvit-coder/mcp/tools-<hash>.json` and shown, under "Instructions from MCP server <name>", in what the group returns when it is opened, after the group's own `instructions`. The cache is rewritten whenever the server starts, so the text the model sees is from the last turn that ran one of the server's tools. Cache files written by versions that did not keep instructions are treated as missing, so the server is started once more to fill them in.

A server whose tools are all removed by `tools.allow` / `tools.deny` has its instructions left out. Instructions that change from turn to turn, such as ones carrying a timestamp, change the system prompt and make the endpoint's prompt cache miss on that turn's first request.

**Behavior notes.** Connections are made concurrently at startup; a server that fails or times out is logged and skipped, never fatal. MCP calls are exempt from the 15s blanket tool timeout and use `call_timeout` instead.

**Long calls and cancellation.** Every `tools/call` carries a progress token in `_meta.progressToken`, and each `notifications/progress` the server sends with that token restarts the call's `call_timeout`. A server that reports progress can therefore keep a call open as long as it needs, for example while a person answers a question, whereas a server that says nothing is given up on after `call_timeout`. When kvit-coder stops waiting for a request (the time ran out, or the turn was stopped), it sends `notifications/cancelled` with the request's id and a reason, so the server can stop the work. Large text results are spilled to a temp file with a truncated preview; binary/image blocks are summarized rather than inlined. A server tool reporting an error is recoverable (the model can retry differently); a transport failure is not.

## Project instructions

Headless runs automatically load `CLAUDE.md` from the directory where `kvit-coder` was launched, then apply the `-p` prompt as the user request. The instructions are sent as user-level context, not appended to the system prompt, matching Claude Code's behavior more closely than `agent_file`.

Where there is no `CLAUDE.md`, or it is empty, `AGENTS.md` in the same directory is read instead. Only one of the two is read, unless the `CLAUDE.md` refers to the other.

**References to other files.** The file can name others as `@path`, as in Claude Code, and their text is sent after its own. A `CLAUDE.md` holding only the line `@AGENTS.md` therefore gives the model what is in `AGENTS.md`.

- The `@` starts a word, anywhere in a line. The path ends at the first space; write a space inside it as `\ `.
- A relative path counts from the folder of the file that names it. A file named this way can name others, up to four references deep, and each file is sent once.
- An `@` in backticks, a fenced code block or an HTML comment is left alone, and so is one that names no file, such as `@someone`.
- A file outside the project is sent only when `workspace.allowed_read_paths` or `allowed_paths` covers it, and `denied_paths` always wins. Claude Code asks in that case; here nobody may be there to ask. This holds under `--yolo` too, because the text goes to the model before it has asked for anything, and a repository written by somebody else could name a private file.
- Files over 256 KB and files that are not text are left out.

A run prints a warning for each file it left out. `-pq` prints none.

Customize or disable this in config:

```yaml
agent:
  project_instructions:
    enabled: true
    path: docs/RULES.md   # the only file looked for; relative to the launch directory, or absolute
```

Or for one run, leaving the config alone: `--no-project-instructions` loads no
file, and `--project-instructions <path>` reads that file instead (it must
exist). A program that starts `kvit-coder` in a folder whose `CLAUDE.md` is
meant for somebody else, such as a developer's notes in an install folder, can
use either.

## The agent file

Append custom instructions to the system prompt without modifying config:

```bash
./kvit-coder -p "refactor auth module" -agent-file AGENT.md
```

Or in config:

```yaml
agent:
  agent_file: AGENT.md
```
