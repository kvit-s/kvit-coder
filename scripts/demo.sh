#!/bin/bash
set -euo pipefail

# Records docs/demo.gif, the short captioned recording of kvit-coder-ui on the
# front page, from docs/demo.tape with charmbracelet/vhs (version 2 or later,
# which draws the terminal itself and needs only ffmpeg beside it), and
# scripts/demo-annotate.py, which needs python3.
#
#   OPENCODE_API_KEY=... scripts/demo.sh    record with OpenCode Go's Muse Spark 1.3
#   scripts/demo.sh --setup                 prepare the scratch folder, record nothing
#
# What it does, in order:
#   1. builds kvit-coder and kvit-coder-ui from the main branch (not from the
#      working tree) into $KVIT_DEMO_DIR/bin, with kc and kcu beside them;
#   2. makes a scratch home folder, $KVIT_DEMO_DIR/home, whose only file is
#      .kvit-coder/config.yaml: config.example.yaml from main plus one model;
#   3. makes $KVIT_DEMO_DIR/work/stats, a small Go package whose median is
#      wrong for an even number of values, so `go test` fails;
#   4. runs vhs on docs/demo.tape with an emptied environment: HOME is the
#      scratch home, PATH holds the scratch binaries, vhs, ffmpeg and go, and
#      the only other variables are the terminal's, the key and KVIT_DEMO=1;
#   5. looks through the recording's screen text and the session it left for
#      this machine's home folder, user name, host name and the key;
#   6. judges the take, and records again with a fresh home folder and project
#      when it is not clean, up to $KVIT_DEMO_TAKES times (default 4);
#   7. adds captions under the terminal and boxes around the cards to a clean
#      take with scripts/demo-annotate.py, and writes the result to
#      docs/demo.gif. The take without them stays in $KVIT_DEMO_DIR/out.
#
# A clean take shows no error or warning line, its first turn ends on a card
# whose "Your call" section offers the fix as the next step, the tape's
# keypress picks it, and the second turn edits the file once. The model does
# not take the same path every time — it may miscount a line and edit twice,
# have its closing report rejected once, or stall — so a take that falls
# short is kept in $KVIT_DEMO_DIR/takes for a look, and only a clean one
# becomes docs/demo.gif.
#
# The model is OpenCode Go's Muse Spark 1.3 at high effort unless these say
# otherwise. At low and medium effort its first card offers no next step about
# half the time, which costs a take. For a local server with no key:
#
#   KVIT_DEMO_BASE_URL=http://localhost:8080/v1 KVIT_DEMO_MODEL=qwen3-coder \
#   KVIT_DEMO_API_BACKEND=chat_completions KVIT_DEMO_KEY_ENV= \
#   KVIT_DEMO_EFFORT= KVIT_DEMO_PROFILE=weak scripts/demo.sh

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
DEMO=${KVIT_DEMO_DIR:-/tmp/kvit-demo}
TAKES=${KVIT_DEMO_TAKES:-4}
BASE_URL=${KVIT_DEMO_BASE_URL-https://opencode.ai/zen/go/v1}
MODEL=${KVIT_DEMO_MODEL-muse-spark-1.3-contributor}
API_BACKEND=${KVIT_DEMO_API_BACKEND-responses}
KEY_ENV=${KVIT_DEMO_KEY_ENV-OPENCODE_API_KEY}
EFFORT=${KVIT_DEMO_EFFORT-high}
CONTEXT=${KVIT_DEMO_CONTEXT-1048576}
PROFILE=${KVIT_DEMO_PROFILE-strong}

setup_only=0
case "${1:-}" in
    --setup) setup_only=1 ;;
    "") ;;
    *) echo "usage: scripts/demo.sh [--setup]" >&2; exit 2 ;;
esac

case "$DEMO" in
    /tmp/*) ;;
    *) echo "demo.sh: KVIT_DEMO_DIR must be under /tmp, it is emptied first" >&2; exit 2 ;;
esac

key=""
if [ -n "$KEY_ENV" ]; then
    key=${!KEY_ENV:-}
    if [ -z "$key" ] && [ "$setup_only" -eq 0 ]; then
        echo "demo.sh: set $KEY_ENV to the key for $MODEL" >&2
        exit 2
    fi
fi

for tool in go git; do
    command -v "$tool" >/dev/null || { echo "demo.sh: $tool is not on PATH" >&2; exit 2; }
done
if [ "$setup_only" -eq 0 ]; then
    for tool in vhs ffmpeg python3; do
        command -v "$tool" >/dev/null || { echo "demo.sh: $tool is not on PATH" >&2; exit 2; }
    done
fi

rm -rf "$DEMO"
mkdir -p "$DEMO/src" "$DEMO/bin" "$DEMO/takes"

# 1. kcu built from main.
git -C "$ROOT" archive --format=tar main | tar -x -C "$DEMO/src"
version=$(git -C "$ROOT" describe --tags --always main)
ldflags="-s -w -X main.version=${version} -X main.commitHash=$(git -C "$ROOT" rev-parse --short main)"
ldflags="${ldflags} -X main.commitDate=$(git -C "$ROOT" log -1 --format=%cd --date=format:%Y%m%d main)"
ldflags="${ldflags} -X main.buildDate=$(date -u +%Y-%m-%d)"
echo "building kvit-coder and kvit-coder-ui ${version} from main"
for target in kvit-coder kvit-coder-ui; do
    (cd "$DEMO/src" && go build -trimpath -ldflags="${ldflags}" -o "$DEMO/bin/$target" "./cmd/$target")
done
ln -s kvit-coder "$DEMO/bin/kc"
ln -s kvit-coder-ui "$DEMO/bin/kcu"

# 2. The scratch home: the example config new installs get, plus the model.
make_home() {
    rm -rf "$DEMO/home"
    mkdir -p "$DEMO/home/.kvit-coder"
    {
        cat "$DEMO/src/config.example.yaml"
        echo
        echo "# Added by scripts/demo.sh for the recording."
        echo "models:"
        echo "  - id: demo"
        echo "    name: \"$MODEL\""
        echo "    model: \"$MODEL\""
        echo "    base_url: \"$BASE_URL\""
        echo "    api_backend: \"$API_BACKEND\""
        [ -n "$KEY_ENV" ] && echo "    api_key_env: \"$KEY_ENV\""
        echo "    context: $CONTEXT"
        [ "$PROFILE" != strong ] && echo "    profile: $PROFILE"
        if [ -n "$EFFORT" ]; then
            echo "    efforts:"
            echo "      - value: $EFFORT"
            echo "        default: true"
        fi
        case "$BASE_URL" in
            https://opencode.ai/*)
                echo "    headers:"
                echo "      - \"User-Agent=kvit-coder\""
                echo "      - \"x-opencode-session=kvit-coder-\${KVIT_RUN_ID}\""
                ;;
        esac
        echo "default_model: demo"
    } > "$DEMO/home/.kvit-coder/config.yaml"
}

# 3. The sample project.
make_project() {
    rm -rf "$DEMO/work"
    mkdir -p "$DEMO/work/stats"
    cd "$DEMO/work/stats"
    cat > go.mod <<'EOF'
module example.com/stats

go 1.22
EOF
    cat > stats.go <<'EOF'
// Package stats has small helpers for summarising a list of numbers.
package stats

import "sort"

// Mean returns the arithmetic mean of xs, or 0 for an empty slice.
func Mean(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	sum := 0.0
	for _, x := range xs {
		sum += x
	}
	return sum / float64(len(xs))
}

// Median returns the middle value of xs, or the mean of the two middle
// values when there is an even number of them. It does not modify xs.
func Median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 0 {
		return s[n/2]
	}
	return s[n/2]
}
EOF
    cat > stats_test.go <<'EOF'
package stats

import "testing"

func TestMean(t *testing.T) {
	if got := Mean([]float64{1, 2, 3, 4}); got != 2.5 {
		t.Errorf("Mean = %v, want 2.5", got)
	}
}

func TestMedian(t *testing.T) {
	cases := []struct {
		in   []float64
		want float64
	}{
		{[]float64{3, 1, 2}, 2},
		{[]float64{4, 1, 3, 2}, 2.5},
	}
	for _, c := range cases {
		if got := Median(c.in); got != c.want {
			t.Errorf("Median(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}
EOF
    cd "$DEMO"
}

make_home
make_project
if [ "$setup_only" -eq 1 ]; then
    echo "prepared $DEMO; nothing recorded"
    exit 0
fi

# 4. The environment the recording runs in. PATH names only the directories
# it needs, so the person's own kc, kcu and config are out of reach.
path="$DEMO/bin"
for tool in vhs ffmpeg go; do
    dir=$(dirname "$(command -v "$tool")")
    case ":$path:" in *":$dir:"*) ;; *) path="$path:$dir" ;; esac
done
path="$path:/usr/local/bin:/usr/bin:/bin"
vars=(HOME="$DEMO/home" PATH="$path" TERM=xterm-256color LANG=C.UTF-8
      KVIT_NO_UPDATE_CHECK=1 KVIT_DEMO=1)
[ -n "$KEY_ENV" ] && vars+=("$KEY_ENV=$key")

# 5. Anything private in the take: the screen text vhs saved holds what the
# terminal showed after each tape command, and the session history holds
# every tool call and result, including anything that scrolled past between
# two of those moments. The key itself is never printed.
private=("$HOME" "$(id -un)@" "$(uname -n)")
[ -n "$key" ] && private+=("$key")
shows_private() {
    local needle found=1
    for needle in "${private[@]}"; do
        if grep -rqF -- "$needle" "$DEMO/out/demo.txt" "$DEMO/home/.kvit-coder/sessions"; then
            echo "  shows a private value (${#needle} characters long)"
            found=0
        fi
    done
    return $found
}

# 6. Whether the take is clean, printing what it showed.
take_is_clean() {
    local screen="$DEMO/out/demo.txt" clean=0 turn edits problems
    turn=$(grep -o '\[[0-9.]*[a-z]*: [^]]* llm[^]]*\]' "$screen" | tail -1 || true)
    edits=$(cat "$DEMO"/home/.kvit-coder/sessions/*/history.jsonl |
        grep '"role":"assistant"' | grep -o '"name":"Edit"' | wc -l || true)
    echo "  the turn: ${turn:-not found on screen}, ${edits} edit(s)"
    problems=$(grep -ho '\[\(error\|warn\)\] [^.]*' "$screen" | sort -u || true)
    if [ -n "$problems" ]; then
        echo "$problems" | sed 's/^/  on screen: /'
        clean=1
    fi
    if [ "$edits" -ne 1 ]; then
        clean=1
    fi
    if ! grep -q "Your call" "$screen"; then
        echo "  the first card offers no next step"
        clean=1
    fi
    if ! grep -q "\[picked 1) .*dispatch" "$screen"; then
        echo "  the keypress did not start the next step"
        clean=1
    fi
    return $clean
}

take=0
while [ "$take" -lt "$TAKES" ]; do
    take=$((take + 1))
    echo "take $take of $TAKES"
    if [ "$take" -gt 1 ]; then
        make_home
        make_project
    fi
    rm -rf "$DEMO/out"
    start=$(date +%s)
    # Each line of vhs's output gets the time it was printed: vhs prints every
    # tape command as it starts, which is what times the captions.
    if ! env -i "${vars[@]}" vhs "$ROOT/docs/demo.tape" 2>&1 |
        while IFS= read -r line; do printf '%s %s\n' "$(date +%s.%N)" "$line"; done \
        > "$DEMO/takes/take-$take.log"; then
        # Most often the model took longer than the tape's two minutes to answer,
        # or its first card offered no next step for the keypress to pick.
        echo "  vhs failed after $(( $(date +%s) - start ))s; see $DEMO/takes/take-$take.log"
        continue
    fi
    echo "  recorded in $(( $(date +%s) - start ))s"
    if shows_private; then
        echo "demo.sh: stopped; the take is in $DEMO/out and docs/demo.gif is unchanged" >&2
        exit 1
    fi
    cp "$DEMO/out/demo.gif" "$DEMO/takes/take-$take.gif"
    if take_is_clean; then
        python3 -I "$ROOT/scripts/demo-annotate.py" "$DEMO/takes/take-$take.log" \
            "$DEMO/out/demo.txt" "$DEMO/out/demo.gif" "$ROOT/docs/demo.gif"
        size=$(stat -c %s "$ROOT/docs/demo.gif")
        length=$(ffprobe -v error -show_entries format=duration -of csv=p=0 "$ROOT/docs/demo.gif" 2>/dev/null || echo "?")
        echo "docs/demo.gif: take $take, $(( size / 1024 )) KB, ${length}s"
        exit 0
    fi
done

echo "demo.sh: no clean take in $TAKES; they are in $DEMO/takes and docs/demo.gif is unchanged" >&2
exit 1
