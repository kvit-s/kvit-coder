# Tools

The tools the model can call. Which of them are switched on, and their options,
is set under `tools:` in `config.yaml`; every key is in
[`configuration.md`](configuration.md).

| Tool | Description |
|------|-------------|
| **Read** | File contents, with partial reads for large files. Files only: a directory path is refused with a pointer to Glob. A PDF is detected from its bytes and its text extracted a page range at a time. Word, Excel and PowerPoint files (.docx, .xlsx, .pptx and their variants) are converted to Markdown, saved in the session's `tmp/` folder, and read from there with the usual line ranges; a long one comes with an outline of its headings. The older .doc, .xls and .ppt formats and OpenDocument files are not converted; Read names them and gives the LibreOffice command that converts one to the newer format, and a way at the text without LibreOffice. Other non-text files — images, archives, databases, compiled output — are named, with the tool or command that opens them, rather than read as bytes. |
| **ReadImage** | Read an image (PNG, JPEG, GIF) so the model can see it. Large images are downscaled. |
| **Edit** | Three modes: **lines** (line ranges), **searchreplace** (find and replace, tolerant of whitespace differences), **patch** (unified diffs). Optional preview mode with confirm or cancel. |
| **Write** | Create a file or overwrite one. |
| **Glob** | Find files by glob pattern (`**/*.go`), or list a directory when called without a pattern. Sorted, capped, build and VCS directories excluded. |
| **Search** | Regular-expression search with glob filters, through ripgrep. |
| **Shell** | Run a command, with timeouts, a working directory, and permission decided from the parsed command line. |
| **Shell.start / Shell.output / Shell.status / Shell.list / Shell.kill / Shell.tune / Observe.wait / Observe.add** | Background processes that keep running while the turn continues: a dev server, a long test run, a build. |
| **Batch** | Several independent tool calls in one request. |
| **Subagent** | Delegate to a child agent with its own context (research read-only, or general which may edit; sequential, fresh context — inline every path/symbol/constraint; the child sees no parent history). Re-read discipline is structural: a general child must read a file before editing it, and the parent must re-read anything the child edited. With output_schema, the child must file its result through structured_output and it comes back as validated JSON. |
| **Subagent.start / Subagent.status / Subagent.output / Subagent.wait / Subagent.kill** | Background fan-out for subagents: spawn children that run while the turn continues, then check, collect, block, or stop each handle. At most max_concurrent (default 8) run at once; one child's failure never cancels its siblings. A model that ends its turn while children run, or with a result it has not read, is told which and goes on; after two such reminders in a row the turn ends, the children still running are stopped, and the turn says so. When a child is stopped before it has finished, by that, by Subagent.kill or by a limit, what is said of it names the files it had changed. |
| **Question** | Ask the person a question rather than guessing, when there is somebody at the terminal. |
| **Finish** | End the turn, with a summary of what was done and where the results are. Present only in a run started with `--until-done`, where it is the one way the turn ends; see [Ending only on Finish](cli.md#ending-only-on-finish). |
| **Web.search / Web.fetch** | Search through the Brave API, and fetch one page as markdown. Both off by default; the search needs a key. |
| **Web.browsing** | A real browser through a Playwright server, behind a tool group that hides its tools until opened. |
| **mcp.\*** | Tools from external [Model Context Protocol](https://modelcontextprotocol.io) servers, over stdio or HTTP. See [`docs/mcp.md`](mcp.md). |

Sending input mid-turn, grouping independent calls, shell command permissions,
background processes and the question tool are covered in
[`sessions.md`](sessions.md).
