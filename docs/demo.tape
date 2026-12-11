# The recording of kvit-coder-ui on the front page. scripts/demo.sh adds its
# captions and boxes and writes the result to docs/demo.gif. kcu is asked
# why a small Go package's test fails; it reads the files, runs the tests and
# ends its turn on a card whose "Your call" section offers the fix as the next
# step. One keypress picks it, and the second turn edits the line, runs the
# tests again and ends on the card that says what changed.
#
# Record it with scripts/demo.sh rather than with vhs directly. The script
# builds kcu from main and runs this tape in a scratch home folder and
# workspace under /tmp, so no file, path or session of the person recording
# it is on screen, and it records again until a take is clean. Run without
# the script, the hidden first line exits the shell and nothing is recorded.
#
# Needs vhs 2.0 or later (https://github.com/charmbracelet/vhs) and ffmpeg.

Output out/demo.gif
Output out/demo.txt

Set Shell bash
Set FontFamily "DejaVu Sans Mono"
Set FontSize 16
Set Width 1100
Set Height 720
Set Padding 20
Set WindowBar Colorful
Set TypingSpeed 45ms
Set Framerate 24

Hide
Type `test "$KVIT_DEMO" = 1 && cd work/stats && clear || exit`
Enter
Sleep 500ms
Show

Sleep 600ms
Type "kcu"
Sleep 300ms
Enter
Wait+Screen@20s /Press Ctrl\+C to exit/
Sleep 1.2s

Type "go test fails in this project. Find out why."
Sleep 600ms
Enter

# The first turn. It is over when kcu draws the card at its prompt; the card
# offers choices when its footer reads "1-2 pick an option". A card with no
# next step never shows that, and the take fails here rather than typing a 1
# that picks nothing.
Wait+Screen@2m /pick an option/
Sleep 7s

# 1 picks the first option on the card, the fix, and starts the second turn.
# kcu notes the pick as "[picked 1) ...]" above the turn it starts, and the
# turn is over when its prompt, "[ui <session>]>", is drawn again below the
# "[6s: 5s llm + 0s tools x4]" line that ends every turn.
Type "1"
Wait+Screen@2m /(?s)\[picked .*llm[^\n]*\].*\[ui [^\n]*\]>/
Sleep 7s
