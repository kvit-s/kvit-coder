package llm

import (
	"fmt"
	"strings"
)

// AttachmentsAfterResults returns msgs with every user message that stands
// between the tool results of one reply moved after the last of those
// results, keeping the order of the results and of the moved messages. It
// returns msgs itself when nothing has to move.
//
// The user messages in that position are the pictures a tool such as
// ReadImage brings back: a tool result is text, so each picture goes to the
// model as a user message of its own. kvit-coder 0.7.6 and earlier wrote that
// message straight after its tool's result, so a reply that read two images
// and two files was sent as result, image, result, image, result, result.
// opencode.ai's Responses endpoint refuses such a request with "400 The
// request contains invalid parameters" once two or more tool results follow a
// user message, with or without a picture in it, and accepts the same
// messages with the user messages after the last result; chat completions
// refuses any message between an assistant message's tool calls and their
// results. The agent writes the pictures after the reply's last result, and
// this puts a session written in the old order into the new one when it is
// sent, so such a session can be continued. Doing it as the request is built
// leaves the session file and the positions compaction counts in it as they
// are, and moves the same messages to the same place in every request, so the
// prompt cache still matches.
func AttachmentsAfterResults(msgs []Message) []Message {
	var out []Message
	copied := 0 // msgs[:copied] is in out
	for i := 0; i < len(msgs); i++ {
		if msgs[i].Role != RoleAssistant || len(msgs[i].ToolCalls) == 0 {
			continue
		}
		// The reply's results are the tool messages that follow it, with
		// user messages in between, up to the first message of any other
		// role. last is the reply's last tool result.
		last := -1
		for j := i + 1; j < len(msgs) && (msgs[j].Role == RoleTool || msgs[j].Role == RoleUser); j++ {
			if msgs[j].Role == RoleTool {
				last = j
			}
		}
		if last < 0 {
			continue
		}
		moved := false
		for j := i + 1; j < last; j++ {
			if msgs[j].Role == RoleUser {
				moved = true
				break
			}
		}
		if moved {
			out = append(out, msgs[copied:i+1]...)
			for j := i + 1; j <= last; j++ {
				if msgs[j].Role == RoleTool {
					out = append(out, msgs[j])
				}
			}
			for j := i + 1; j < last; j++ {
				if msgs[j].Role == RoleUser {
					out = append(out, msgs[j])
				}
			}
			copied = last + 1
		}
		i = last
	}
	if out == nil {
		return msgs
	}
	return append(out, msgs[copied:]...)
}

// DescribeMessages says what a request's messages are without their content:
// how many there are, then each one in order as its position, its role, the
// size of its text, its tool calls and its pictures, as in
//
//	9 messages, 2 images (374KB), 8KB of text: [0] system 1KB; [1] user 264B;
//	[2] assistant 0B 4 calls 412B; [3] tool 189B; [4] tool 186B; ...;
//	[8] user 136B + image 1568x882 203KB
//
// It is what the log says about a request the endpoint refused, so the shape
// of the request can be compared with one that was accepted without the
// conversation being copied into the log.
func DescribeMessages(msgs []Message) string {
	var b strings.Builder
	images, imageBytes, text := 0, int64(0), 0
	for i, m := range msgs {
		if i > 0 {
			b.WriteString("; ")
		}
		size := len(m.Content) + len(m.ReasoningContent)
		text += size
		fmt.Fprintf(&b, "[%d] %s %s", i, m.Role, formatImageBytes(int64(size)))
		if n := len(m.ToolCalls); n > 0 {
			args := 0
			for _, tc := range m.ToolCalls {
				args += len(tc.Function.Arguments)
			}
			text += args
			fmt.Fprintf(&b, " %d call%s %s", n, plural(n), formatImageBytes(int64(args)))
		}
		for _, img := range m.Images {
			n := img.Size
			if n == 0 {
				n = int64(len(img.Data))
			}
			images++
			imageBytes += n
			b.WriteString(" + image")
			if img.Width > 0 && img.Height > 0 {
				fmt.Fprintf(&b, " %dx%d", img.Width, img.Height)
			}
			fmt.Fprintf(&b, " %s", formatImageBytes(n))
			if len(img.Data) == 0 {
				b.WriteString(" not loaded")
			}
		}
	}
	head := fmt.Sprintf("%d message%s", len(msgs), plural(len(msgs)))
	if images > 0 {
		head += fmt.Sprintf(", %d image%s (%s)", images, plural(images), formatImageBytes(imageBytes))
	}
	head += fmt.Sprintf(", %s of text", formatImageBytes(int64(text)))
	if len(msgs) == 0 {
		return head
	}
	return head + ": " + b.String()
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
