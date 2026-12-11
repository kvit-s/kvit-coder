#!/usr/bin/env python3
"""Adds captions and highlight boxes to the demo recording.

scripts/demo.sh runs this after a clean take, to make docs/demo.gif from the
recording vhs leaves in the scratch folder. It needs three files the take
leaves behind:

  vhs.log    vhs's output with the time each line was printed in front of it.
             vhs prints each tape command as it starts, so this says when the
             request was sent, when the first card appeared, when 1 was pressed
             and when the second card appeared.
  demo.txt   the screen text vhs saved after each tape command, which says on
             which rows the card's "Your call" section and the final card sit.
  demo.gif   the recording.

The captions go in a strip added under the terminal, so they cover nothing.
The boxes are drawn over the terminal, at rows converted to pixels with the
geometry docs/demo.tape produces (1100x720, FontSize 16, Padding 20, a window
bar): if the tape's size or font changes, measure ROW_TOP, ROW_HEIGHT,
COL_LEFT and COL_WIDTH again from a frame.

    python3 scripts/demo-annotate.py vhs.log demo.txt demo.gif out.gif
"""

import os
import shutil
import subprocess
import sys
import tempfile

# Where terminal row 0 starts and how tall a row is, and where column 0
# starts and how wide a column is, in pixels.
ROW_TOP = 57.6
ROW_HEIGHT = 19.2
COL_LEFT = 35
COL_WIDTH = 10.0
ROWS = 34
WIDTH, HEIGHT = 1100, 720
BOX_LEFT, BOX_RIGHT = 24, 1076

STRIP = 56                 # caption strip height under the terminal
STRIP_COLOR = "0x262640"
BOX_COLOR = "0xffb000"
TEXT_COLOR = "white"
FONT_SIZE = 21

# The snapshots in demo.txt are separated by a line of 80 of these.
SNAPSHOT_RULE = "─" * 80


def fail(msg):
    sys.exit("demo-annotate: " + msg)


def read_times(log_path):
    """Seconds into the GIF of each moment the captions follow."""
    events = []
    for line in open(log_path, encoding="utf-8", errors="replace"):
        stamp, _, text = line.rstrip("\n").partition(" ")
        try:
            events.append((float(stamp), text.strip()))
        except ValueError:
            continue

    def first(pred, after=-1):
        for i, (_, text) in enumerate(events):
            if i > after and pred(text):
                return i
        fail("the vhs log does not show the step the captions need")

    # The two waits of docs/demo.tape that bracket the model's turns: the one
    # for the card's choices starts as the request is sent, and the one for
    # "[picked" starts as 1 is pressed.
    show = first(lambda t: t == "Show")
    ask = first(lambda t: t.startswith("Wait") and "pick an option" in t, show)
    card = first(lambda t: t.startswith("Sleep"), ask)
    press = first(lambda t: t == "Type 1", card)
    second = first(lambda t: t.startswith("Wait") and "picked" in t, press)
    done = first(lambda t: t.startswith("Sleep"), second)
    t0 = events[show][0]
    return {name: events[i][0] - t0 for name, i in
            (("ask", ask), ("card", card), ("press", press), ("done", done))}


def read_rows(screen_path):
    """Rows of the "Your call" section on the live card, the row and columns of
    its option 1, and the rows of the final card."""
    text = open(screen_path, encoding="utf-8").read()
    snaps = [s.split("\n") for s in text.split(SNAPSHOT_RULE + "\n") if s.strip()]

    def dotted_after(rows, start):
        for i in range(start, len(rows)):
            if rows[i].startswith("╌"):
                return i
        fail("no card separator on screen")

    live = next((s for s in snaps if "pick an option" in "\n".join(s)), None)
    if live is None:
        fail("no snapshot shows the card with its choices")
    if len(live) != ROWS:
        fail(f"the screen has {len(live)} rows, not {ROWS}; measure the geometry again")
    call = next(i for i, r in enumerate(live) if "── Your call ──" in r)
    choice = (call, dotted_after(live, call) - 2)

    # Option 1 as kcu draws it, "[1] Fix it", up to the gap before option 2.
    option_row = next(i for i in range(call, len(live)) if "[1] " in live[i])
    row = live[option_row]
    first = row.index("[1] ")
    rest = row[first:]
    gap = rest.find("  ")
    last = first + (gap if gap > 0 else len(rest.rstrip()))
    option = (option_row, first - 1, last + 1)

    final = snaps[-1]
    happened = next(i for i, r in enumerate(final) if "── What happened ──" in r)
    headline = max(i for i, r in enumerate(final[:happened]) if r.startswith("● "))
    result = (headline, dotted_after(final, happened) - 2)
    return choice, option, result


def box(rows, start, end):
    top = int(ROW_TOP + rows[0] * ROW_HEIGHT) - 5
    bottom = int(ROW_TOP + (rows[1] + 1) * ROW_HEIGHT) + 3
    return (f"drawbox=x={BOX_LEFT}:y={top}:w={BOX_RIGHT - BOX_LEFT}:h={bottom - top}"
            f":color={BOX_COLOR}:t=3:enable='between(t,{start:.2f},{end:.2f})'")


def option_box(option, start, end):
    row, first, last = option
    top = int(ROW_TOP + row * ROW_HEIGHT) - 6
    bottom = int(ROW_TOP + (row + 1) * ROW_HEIGHT) + 4
    left = int(COL_LEFT + first * COL_WIDTH) - 6
    right = int(COL_LEFT + last * COL_WIDTH) + 6
    return (f"drawbox=x={left}:y={top}:w={right - left}:h={bottom - top}"
            f":color={BOX_COLOR}:t=4:enable='between(t,{start:.2f},{end:.2f})'")


def font_file():
    if shutil.which("fc-match"):
        path = subprocess.run(["fc-match", "-f", "%{file}", "DejaVu Sans:bold"],
                              capture_output=True, text=True).stdout.strip()
        if path and os.path.exists(path):
            return path
    return "/usr/share/fonts/truetype/dejavu/DejaVuSans-Bold.ttf"


def main():
    if len(sys.argv) != 5:
        fail("usage: demo-annotate.py vhs.log demo.txt demo.gif out.gif")
    log_path, screen_path, gif_path, out_path = sys.argv[1:]
    t = read_times(log_path)
    choice_rows, option, result_rows = read_rows(screen_path)
    end = 1e6

    captions = [
        (0, t["ask"], "Start kcu in a project and ask it something"),
        (t["ask"], t["card"], "kcu reads the code and runs the tests"),
        (t["card"], t["card"] + 3.5, "The turn ends on a card that proposes the next step"),
        (t["card"] + 3.5, t["press"] + 1.0, "One key accepts it: here, 1"),
        (t["press"] + 1.0, t["done"], "The fix runs as the next turn"),
        (t["done"], end, "The new card says what changed and how it was checked"),
    ]

    with tempfile.TemporaryDirectory() as tmp:
        font = font_file()
        filters = [f"pad=iw:ih+{STRIP}:0:0:color={STRIP_COLOR}",
                   # The "Your call" section, then just option 1 for the two
                   # seconds before it is picked.
                   box(choice_rows, t["card"], t["press"] - 2.0),
                   option_box(option, t["press"] - 2.0, t["press"]),
                   box(result_rows, t["done"], end)]
        for n, (start, stop, words) in enumerate(captions):
            path = os.path.join(tmp, f"caption{n}.txt")
            with open(path, "w", encoding="utf-8") as f:
                f.write(words)
            filters.append(
                f"drawtext=fontfile={font}:textfile={path}:fontsize={FONT_SIZE}"
                f":fontcolor={TEXT_COLOR}:x=(w-text_w)/2:y=h-{STRIP}+({STRIP}-text_h)/2"
                f":enable='between(t,{start:.2f},{stop:.2f})'")
        graph = (",".join(filters) +
                 ",split[a][b];[a]palettegen=max_colors=256:stats_mode=full[p];"
                 "[b][p]paletteuse=dither=none")
        subprocess.run(["ffmpeg", "-v", "error", "-y", "-i", gif_path,
                        "-filter_complex", graph, "-fps_mode", "vfr", "-loop", "0", out_path],
                       check=True)
    print(f"annotated: request sent at {t['ask']:.1f}s, card at {t['card']:.1f}s, "
          f"1 pressed at {t['press']:.1f}s, fix done at {t['done']:.1f}s")


if __name__ == "__main__":
    main()
