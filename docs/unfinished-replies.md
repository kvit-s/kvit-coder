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

### The two model rows compared

The replays above gave `muse-spark-1.2-contributor` too few samples to compare
with 1.3. Late on 10 December 2026 the thirty-file task was run six times with
each model, at effort `high` on the same endpoint, with `--until-done` (so a
stop could not end a run early and every reply was counted) and the same six
sets of notes for both models. A stop is a reply with no tool call before all
30 lines were written; the task's prompt and the system prompt were otherwise
as in the runs above.

| Model | Runs | Model replies | Stops | Stop rate (95% interval) | Runs right | Mean run time |
|---|---:|---:|---:|---|---:|---:|
| `muse-spark-1.2-contributor` | 6 | 375 | 0 | under 1 in 126 | 6 of 6 | 112 s |
| `muse-spark-1.3-contributor` | 6 | 394 | 19 | 1 in 21 (1 in 32 to 1 in 13) | 6 of 6 | 188 s |

"Runs right" means all 30 lines of `summary.md` correct and the number of blue
shipments stated in the `Finish` summary. Every run ended `ended: report
(Finish)` with exit status 0, and no run had two stops in a row: after each
nudge the model made the call. 1.3's stops cost it about four more replies per
run, and several of them were long (five between 16 KB and 25 KB of the
model's reasoning), which is most of the difference in run time. All 19 came
within the first eleven of the thirty notes.

The 19 stops have the shapes listed at the top of this page: a sentence about
the next step, often followed by words from other languages ("difícil?",
"yönetimi?", "hindi ko alam kung bakit…", "денежная?"), emoji or a stray
number, and the model's reasoning about how to send its call ("Need to keep
pairing. Let's send Write."). Three of them were worded unlike anything the
check looked for, and would have ended a run without `--until-done` as
`answer`: two short ones in which the model told itself to make the call
("So include tool call. … Proceed Read note-02.", "So include Read. денежная?
Just do it.они", the Russian letters glued to the full stop) and 4 KB of the
same ("Now send tool. … Sending tool now. … End."). The check now reads that
kind of sentence too (see below), and recognises all 19.

1.3's rate here, one stop in 21 replies, agrees with the one in 33 measured
earlier the same day on this task (4 in 133, an interval of 1 in 85 to 1 in
13). 1.2 did not stop once. On this task and this evening, 1.2 finished the
same work correctly in fewer replies and less time; whether that holds for the
write-ups, which are longer and use more tools, was not measured.

### Two replies the check missed

On the evening of 10 December 2026, with kvit-coder 0.7.4 and the check
described below, the two write-ups still missing (8 and 9 December) were run
again. Both ended `ended: answer` with exit status 0 and no report, on replies
the check took for answers:

| Day | Last reply | Why it was taken for an answer |
|---|---|---|
| 8 December | 36 KB of the model's planning: a Shell command of about twenty lines written out as plain lines (`mkdir -p "$S"`, `head -c 2200 …/live.md`, `sed -n '1962,2055p' …`, `./build/hub.exe day frames --day 2026-12-08 …`), then "Good. Emit with timeout 120. … This reasoning is getting long – emit now. … Good. Emit." | no call markup, no chat-template header and no JSON; "Emit." matched no sentence pattern |
| 9 December | "I’ve mapped the day’s shape — from day-job checks to evening builds — now reading the detailed evidence for each block. یه لحظه." | the two Persian words at the end ("one moment") were read as the last sentence |

The check now reads both. Shell commands written as plain lines, at least two
of them outside any code block, in a reply that also has words of the model
planning its call ("emit", "proceed", "final command"), count as a tool call
written as text. A sentence or clause that is only "emit", "emit now" or "emit
with timeout N" counts as the model talking about its call. Words at the end of
a reply in another script than the rest of it are set aside before the last
sentence is read. The two replies are test cases in
`internal/agent/until_done_test.go`.

The same evening's thirty-file runs added a third kind, the model telling
itself to make the call without the article an answer would use ("So include
tool call.", "Proceed Read note-02.", "Now send tool."): one such sentence in a
reply of up to 400 characters, or three in a longer one, now counts as the
model talking about its call.

Five more replies the check would have missed in 0.7.4 is the reason for
`--until-done` (below): a stop can be worded in more ways than any list of
patterns covers.

### Titles taken for progress notes

Checking these readings against every reply that ended a turn in the sessions
at hand (1,684: 262 from kvit-hub's write-ups, gathers and deep dives on the
Windows PC since 20 November, and 1,422 on the development machine, most of
them short requests from Kvit Works for a title, a summary or a commit
subject) showed a fault in the check as 0.7.4 shipped it. A title led by a verb
in -ing, such as "Prompting Consistency Investigation" or "Pushing code to
GitHub", was read as a progress note. On 10 December one title request was
told to go on three times, ran shell commands to satisfy the nudges, and ended
`unfinished` with exit status 3.

A reply of one short line with no sentence in it, nothing closing it, and no
"now" or "next" is now taken as an answer. Every reply that stopped a job
half-way in these sessions ended in a full stop, a stray mark or call markup,
so none of them is affected. Over the 1,684 replies, the readings of this
version flag 95 where 0.7.4 flagged 170: the two replies of the table above
are added, 77 titles and labels are no longer flagged, and all 67 stops in
kvit-hub's sessions still are. Of the 28 still flagged on the development
machine, 14 are answers in JSON to programs that asked for JSON, and the
other 14 are interactive replies from October and November; a wrong reading
there costs one more request.

### A step said before the last sentence

On 11 December 2026 a Kvit Works turn on `muse-spark-1.3-contributor:high`
(kvit-coder 0.7.6) read code for 56 seconds with 19 calls and ended, having
changed nothing, on "I'm changing the Other box so typed text adds to your
checked picks on multi-pick questions, and combining both when sending the
answer. Single-pick questions keep the current either-or." The check read only
the last sentence, which says what the change leaves alone, and took the reply
for an answer. Later in the same session it took "The fast conversation tests
pass. Now I'll locate and run the window-level question tests." followed by a
line "(Tool use suppressed — commentary only.)" for an answer in the same way.

A reply of up to 400 characters is now read sentence by sentence; a longer one
is still read by its last sentence, because in a report a sentence about the
next step before the last one is usually about work already done or left to
the person. Over the 1,449 replies without a tool call in the sessions on the
development machine that day, reading every sentence of a short reply flagged
seven more. Three were stops: the two above and "Now implementing. First, the
new `ui/clientlog` package:" of 8 October. The other four were answers, each
flagged only because a sentence before the last began with a verb in -ing
("Assuming no further work needed — leaving the fix as is. No follow-up: …",
and two answers in JSON whose quoted text began "ruling R54" and "Pressing
this records your answer"). Those signs are therefore left out before the last
sentence, and a reply in JSON is not read this way; with both exclusions the
reading flags the three stops and nothing else among the 1,449.

## Conclusion

The rate at which `muse-spark-1.3-contributor` stops without a call rose
about seventy-fold between the morning of 8 December and the morning of 9
December 2026, and the same rate appears on a task unrelated to the job. Its
cause is on the model's side: the model served under this name, its serving,
or the way the endpoint turns its tool-call syntax into calls. The signs in the
stopped replies (stray tokens from other languages and the model's call syntax
coming out as text) fit a change there. `muse-spark-1.2-contributor`, on the
same endpoint the same evening, did not stop once in 375 replies. Nothing
measured here says when or whether 1.3 will change back.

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

A caller that does not need the answer's wording, such as a job whose result
is files, can take the reading out of the decision with `--until-done`
([cli.md](cli.md#ending-only-on-finish)). The model is then given a `Finish`
tool and told that only a call to it ends the turn; every reply without a
tool call, an answer included, is answered with the same kind of nudge, and
after `agent.unfinished_nudges` of them in a row the turn ends `unfinished`
with exit status 3. A model that stops without a call is therefore never
taken to have finished, whatever its reply says, at the cost of one more
request when it writes its answer as text before calling `Finish`.

From this version, each model call in the log has its `finish_reason`, and any
part of a response the client could not read is logged as `skipped`, so the
next investigation of this kind has them.
