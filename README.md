# kvit-coder

[![Test](https://github.com/kvit-s/kvit-coder/actions/workflows/test.yml/badge.svg?branch=main)](https://github.com/kvit-s/kvit-coder/actions/workflows/test.yml)
[![Release](https://img.shields.io/github/v/release/kvit-s/kvit-coder?sort=semver)](https://github.com/kvit-s/kvit-coder/releases/latest)

kvit-coder is a terminal coding agent that uses little memory and works with
local and hosted models. The interactive front end, `kvit-coder-ui` (`kcu`),
starts `kvit-coder` (`kc`) for each turn. The agent sends your prompt to the
model, runs the tools it requests and exits after printing the answer.

The project began as an experiment in coding with weaker local models.
Models inherit `agent.profile`, which defaults to `strong`. If a model often
miscounts line numbers or repeats tool calls, set
[`profile: weak`](docs/configuration.md#agent) for that model. The agent
then checks edits before applying them and detects repeated calls.

It uses a small amount of RAM compared to the hundreds of MB other agents use. A session holds about 25 MB between
turns, whatever its length, and about half of that is program code that every open session shares, so each further
session adds about 11 MB. A turn adds 30–37 MB while it runs. See the
[10 December 2026 measurements](docs/agents-ram.md#long-sessions).
This is important to me as I often have dozens of agents opened/running/waiting at any moment.

The [WSL2 snapshot from 7 September 2026](docs/agents-ram.md) shows average
memory per session. The single kvit-coder reading includes the interface
and the agent at one point during a turn.

| Agent | Sessions measured | Resident RAM per session | RAM plus swap per session |
| --- | ---: | ---: | ---: |
| Claude Code | 8 | 341 MB | 384 MB |
| Codex | 2 | 261 MB | 717 MB |
| grok (unpublished) | 3 | 221 MB | 237 MB |
| kvit-coder | 1 | 27 MB | 27 MB |

![kcu explains why a Go test fails. After you press 1, it fixes the median calculation and shows the tests passing.](docs/demo.gif)

## Install

```bash
curl -fsSL https://raw.githubusercontent.com/kvit-s/kvit-coder/main/install.sh | sh
```

It installs the latest release into `~/.local/bin`: `kvit-coder` and
`kvit-coder-ui`, with `kc` and `kcu` as their short names. When that folder is
not on your PATH it prints the `export PATH=…` line to add to your shell's
startup file. `KVIT_BIN_DIR` installs into another folder and `KVIT_VERSION`
installs another release, such as `v0.7.3`.

To build from source, see [`CONTRIBUTING.md`](CONTRIBUTING.md).

**Windows (native, 10/11).** Download the installer for your machine
(`kvit-coder_<version>_windows_amd64_setup.exe`, or `arm64`) from the
[latest release](https://github.com/kvit-s/kvit-coder/releases/latest) and run
it. It installs for your user only, without an administrator prompt, into
`%LOCALAPPDATA%\Programs\kvit-coder`, adds that folder to your user PATH, puts
`kc.exe` and `kcu.exe` beside `kvit-coder.exe` and `kvit-coder-ui.exe` as the
short names, and seeds `%USERPROFILE%\.kvit-coder\config.yaml` when there is
none. Open a new terminal afterwards so it sees the new PATH. Uninstall it from
Settings > Apps; that removes the PATH entry and leaves
`%USERPROFILE%\.kvit-coder` alone.

Without the installer, download the portable zip
(`kvit-coder_<version>_windows_amd64_portable.zip`, or `arm64`), extract it
where you want to keep it (e.g. `C:\apps\kvit-coder`), then run the
`install.ps1` inside that folder. It does the same for the folder it runs from:

```powershell
powershell -ExecutionPolicy Bypass -File install.ps1
```

Or install a published release straight into `%USERPROFILE%\bin`, which the
script also puts on the PATH:

```powershell
irm https://raw.githubusercontent.com/kvit-s/kvit-coder/main/install.ps1 | iex
```

**Updating.** [`kvit-coder update`](docs/cli.md#kvit-coder-update) (or
`kc update`) installs the newest release after checking the download
against the release's `checksums.txt`.
`kvit-coder update v0.7.6` installs a specific release. Use
`kvit-coder update --check` to check for updates without installing one.
These commands run without prompting and leave running programs alone.

In `kcu`, `:update` installs the latest release and restarts the same session
unless you have images waiting to send. If you select an older release,
`kcu` asks before downgrading. See [update commands](docs/cli.md#update-commands).

**Platforms.** Development and daily use are on Linux, including Windows
Subsystem for Linux (WSL). To run natively on Windows 10 or 11 (amd64 or
arm64), install Git for Windows to get `sh.exe`, `grep` and `git`. The
[GitHub Actions workflow](.github/workflows/test.yml) runs the full test
suite on Linux. On Windows it builds the programs, runs `go vet` and tests
the amd64 installer. Releases also include untested macOS builds.

## Configure

Run `kcu`. If you haven't configured a model, choose **Set up a model
provider** to start setup. You can also choose **Continue without a model**
and run `:setup` later.

Choose OpenCode Zen, OpenCode Go, a local llama.cpp, vLLM, Ollama or
LM Studio server, or another compatible endpoint. Enter a key if prompted
and tick the models you want. `kcu` gets the protocol, context size and
effort levels from the endpoint and the [models.dev](https://models.dev)
catalog. It saves the models to `~/.kvit-coder/models.yaml` and the key to
`~/.kvit-coder/credentials.json`, leaving `config.yaml` alone.

Once you save a model, `kcu` offers web search, which needs a Brave Search
API key. Use `:setup` to add models or turn web search on or off,
`:models` (or `:model`) to switch models, and `:keys` to replace a key.
See [setting up models](docs/cli.md#setting-up-models).

The installers put a copy of [`config.example.yaml`](config.example.yaml) at
`~/.kvit-coder/config.yaml` (on Windows: `%USERPROFILE%\.kvit-coder\config.yaml`),
and kcu offers to write it when there is none. It holds everything except the
model; a model can also be written into it by hand
([`docs/models.md`](docs/models.md)).

Without `-config`, both binaries take the first of `$KVIT_CODER_CONFIG`,
`./config.yaml`, `~/.kvit-coder/config.yaml` (`%USERPROFILE%\.kvit-coder\config.yaml`
on Windows), and `config.yaml` beside the binary with symlinks resolved.
When searching the current directory, they skip `./config.yaml` unless it
has an `llm:` or `models:` section.

Every key is documented in
[`docs/configuration.md`](docs/configuration.md), including the parts
`config.example.yaml` leaves out: defining more than one model and switching
between them, Model Context Protocol (MCP) servers that provide external tools,
tool groups that hide tools until the model asks for them,
and the path and shell safety rules.

## Run

```bash
# Interactive. By default, the current directory is the workspace.
kcu

# One turn, headless. This is what you script against.
kvit-coder -p "Find all TODO comments in the codebase"

# Only the final answer on stdout.
kvit-coder -pq "What does main.go do?"
```

With `-p` or `-pq`, the agent exits after one turn. If the turn fails, it
exits with a nonzero status and says why. By default the terminal shows
styled Markdown. Piping the answer or setting `NO_COLOR` or `TERM=dumb`
keeps the Markdown plain. With `--json`, the agent writes the answer and
turn statistics as one JSON object. See [all flags](docs/cli.md).

Editors can use [`kvit-coder acp`](docs/cli.md#kvit-coder-acp) to send
multiple prompts to one process over the Agent Client Protocol.

## Running commands on your machine

The agent can edit files and run shell commands. For paths outside the
workspace, `workspace.path_safety_mode` defaults to `ask_once`. If you
approve access, the same tool can use that path again for the rest of the
turn. With `ask_always`, the agent asks each time. You can also choose
`allow`, `block` or `warn`.

The agent parses each shell command line and checks each command separately
against its built-in rules and the allow and deny lists in `tools.shell`.
If it refuses a command, the model gets the reason and can try another
approach.

`--yolo` allows access outside the workspace and approves most shell commands
that would prompt you. It leaves explicit denials in place. You still need
to approve `dd`, `mkfs`, `mkfs.*` and `mke2fs` unless you've already granted
permission. See [command permissions](docs/sessions.md#command-permissions).

## Documents

[`docs/`](docs/) holds the reference documentation: the
[tools the model can call](docs/tools.md), every
[command-line flag](docs/cli.md), every [configuration key](docs/configuration.md),
[how to add an OpenCode model](docs/models.md),
[sessions and steering](docs/sessions.md), [external tools](docs/mcp.md), the
[memory measurements](docs/agents-ram.md) quoted above, and
[how the program is built](docs/architecture.md), including why `kcu` starts
a process per turn and how sessions are stored on disk.

## License

MIT
