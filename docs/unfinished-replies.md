# Replies that stop before the work is done

Measurements of a model that began, in December 2026, to end headless turns
half-way through a job, and of what kvit-coder does about it. The mechanism
itself is described in [cli.md](cli.md#how-a-turn-ended); this page is the
evidence behind it, kept as `agents-ram.md` keeps its measurements.

## The problem

A turn ends when the model replies without a tool call. kvit-coder used to take
any such reply as the answer. A model can also reply without a call while the
work is half done: it says what it will do next and stops, writes the call out
as text instead of making it, falls into repeating a few sentences, or is cut
off by the output limit. The turn then ended, the process exited 0, and the
program that started it could not tell this from a finished job.

## The case that showed it

A daily-report job runs `kvit-coder -p` once a morning on a Windows PC, with
`muse-spark-1.3-contributor` at effort `high`, served through OpenCode Go
(`https://opencode.ai/zen/go/v1`, Responses API). A report takes 50 to 120
model replies. Counted over every run of that job from 20 November to
10 December 2026:

| Period | Turns | Model replies | Turns that stopped early |
|---|---:|---:|---:|
| 20 November to 8 December | 27 | 2,015 | 1 |
| 9 and 10 December | 8 | 221 | 8 |

That is about one stop in 2,000 replies before, and one in 28 after. kvit-coder,
its configuration and the model row did not change between the two periods.

The eight replies that ended turns on 9 and 10 December:

| Shape | Example (cut where long) |
|---|---|
| says what it will do next | "Scaffold validated. Now writing the report prose." |
| says what it will do next | "The day's outline is mapped — digging into the time breakdowns and work threads next.⁶" |
| says what it will do next | "Working through the remaining blocks — nearly finished with the evidence pass.⁶" |
| says what it will do next | 1,088 characters ending "Writing the rules file to the data folder now (…)." |
| tool call written as text | 24 KB of the model's own reasoning, ending "Now output ONLY the tool call. … Ensure exact recipient "default.Shell". Here." |
| tool call written as text | 125 KB of reasoning, then a `Write` call as `<atem:function_calls><atem:invoke name=…>` markup |
| tool call written as text | "… Pulling task and milestone lists.ermekar to=default.Shell묘<atem:function_calls> …" |
| repeats itself | 34 KB cycling through five sentences, one of them 190 times |

Several hold things a model does not normally put in an answer: words from
other languages in the middle of an English sentence (Hungarian, Russian,
Korean, Bengali), its private reasoning, a chat-template header
(`to=default.Shell`, the form OpenAI's harmony format uses to address a tool),
function-call markup with a made-up namespace, and a stray superscript digit at
the end. In the 2,015 replies before 9 December such a thing appears once (two
Chinese characters, in a run that still finished). None of the tool results the
model read contained call markup, so it did not copy it from its input.

## Measurements

Both were made on 10 December 2026 against the same endpoint and model.

### A task with nothing of the job in it

Thirty three-line text files, to be read one per reply and summarised one line
per file into `summary.md`: about 60 tool calls, at 9,000 to 25,000 tokens of
context, with no project instructions and no transcripts. Three runs, with the
nudges described below:

| Run | Model calls | Replies that stopped without a call | Result |
|---|---:|---:|---|
| 1 | 64 | 2: a `Read` written as `to=default.Read` text, after a Vietnamese word and the model's reasoning about its own call syntax; "Let's do it." | finished, 30 of 30 lines right |
| 2 | 7 | 2: reasoning about `<atem:function_calls>` blocks; "Reading the next file. 🌐" | stopped at 2 of 30 lines |
| 3 | 62 | 0 | finished, 30 of 30 lines right |

Four stops in 133 replies, one in 33, is the rate of the failed reports, on a
task that shares nothing with them. Each of the three nudges sent was followed
by the call. The fourth stop was not recognised, because the emoji after
"Reading the next file." was read as the last sentence; the check now strips
trailing emoji first, and recognises all four.

### Replaying a stopped call

The full context of two calls that had stopped, 73,000 and 230,000 tokens, was
sent again several times each, recording the raw response and running no tool.
The replay cannot include the encrypted reasoning items a turn sends back with
each earlier reply, since the session does not store them.

| Context | Model, effort, prompt | Replies that made a call |
|---|---|---:|
| 73k | 1.3, high, system prompt as it was | 6 of 6 |
| 73k | 1.3, high, with the line "A reply with no tool call ends your turn …" | 6 of 6 |
| 73k | 1.3, medium | 6 of 6 |
| 73k | 1.3, low | 6 of 6 |
| 73k | 1.3, high, `weak` profile | 6 of 6 |
| 73k | `muse-spark-1.2-contributor`, high | 6 of 6 |
| 230k | 1.3, high | 4 of 4 |
| 230k | 1.3, high, with the new line | 4 of 4 |
| 230k | 1.2, high | 4 of 4 |

At one stop in 30, these 48 samples would be expected to show one or two stops,
so they neither show that a setting helps nor rule it out. They do show that
neither context makes the model stop every time: a stop is a chance on each
reply, which is why asking again recovers it. Every response had status
`completed` and only `reasoning`, `message` and `function_call` items, so
kvit-coder was not dropping part of an answer. The endpoint reports temperature 1
and top_p 1 on every response, so each reply is a fresh sample.

## Conclusion

The rate at which this model stops without a call rose about seventy-fold
between the morning of 8 December and the morning of 9 December 2026, and the
same rate appears on a task unrelated to the job. Its cause is on the model's
side: the model served under this name, its serving, or the way the endpoint
turns its tool-call syntax into calls. The signs in the stopped replies (stray
tokens from other languages and the model's call syntax coming out as text)
fit a change there. Nothing measured here says when or whether it will change
back.

## What kvit-coder does

Before ending a turn on a reply with no tool call, kvit-coder reads it for the
four shapes above (`internal/agent/unfinished.go`). When it finds one, it adds a
short `<system-reminder>` message telling the model the reply made no call and
asking for the next call, or the final answer if the work is done, and sends the
conversation again. It does this up to `agent.unfinished_nudges` times in a row
(3 by default), starting the count again after every reply that makes a call.
A turn that still stops ends with `unfinished` or `tool-call-as-text`, exit
status 3, and a notice in the session. The system prompt also now says that a
reply with no tool call ends the turn.

Checked against the 35 turns above, the reading takes all 26 answers of the
finished turns for answers and recognises all nine turns that stopped early. It
can still be wrong both ways: a progress note worded unlike any of the patterns
is taken for an answer, and an answer that ends on a sentence about the next
step costs one more request.

From this version, each model call in the log has its `finish_reason`, and any
part of a response the client could not read is logged as `skipped`, so the
next investigation of this kind has them.
