package main

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
)

// solidPNG is a small PNG of one colour, base64-encoded as an ACP image
// block carries it.
func solidPNG(t *testing.T, c color.RGBA) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

// userParts is the first user message of a chat-completions request with
// pictures, as text parts and, for each picture, its base64 data.
func userParts(t *testing.T, req map[string]any) []string {
	t.Helper()
	messages, _ := req["messages"].([]any)
	for _, m := range messages {
		msg := m.(map[string]any)
		parts, ok := msg["content"].([]any)
		if msg["role"] != "user" || !ok {
			continue
		}
		var out []string
		for _, p := range parts {
			part := p.(map[string]any)
			switch part["type"] {
			case "text":
				out = append(out, part["text"].(string))
			case "image_url":
				url := part["image_url"].(map[string]any)["url"].(string)
				out = append(out, strings.TrimPrefix(url, "data:image/png;base64,"))
			}
		}
		return out
	}
	t.Fatalf("no user message with pictures in %v", req["messages"])
	return nil
}

// TestACPPromptPicturesGoWhereTheTextNamesThem: Kvit Works sends a message
// that names each picture by path on its own line, then the pictures as image
// blocks whose uri is that path. The model is sent each picture right after
// the line that names it, so "about a." follows the picture of a.png and
// "about b." the picture of b.png; a later process that resumes the session
// sends the first message the same way.
func TestACPPromptPicturesGoWhereTheTextNamesThem(t *testing.T) {
	f := newACPFixture(t, "")
	red := solidPNG(t, color.RGBA{255, 0, 0, 255})
	blue := solidPNG(t, color.RGBA{0, 0, 255, 255})
	text := "First ![pasted image|320](/p/a.png)\nabout a.\n![pasted image|200](/p/b.png)\nabout b."
	want := []string{
		"First ![pasted image|320](/p/a.png)\n",
		red,
		"about a.\n![pasted image|200](/p/b.png)\n",
		blue,
		"about b.",
	}
	check := func(t *testing.T, got []string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("user message parts %q, want %q", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("part %d is %.60q, want %.60q", i, got[i], want[i])
			}
		}
	}

	c := startACP(t, f.config)
	c.call("initialize", map[string]any{"protocolVersion": 1})
	id := c.call("session/new", map[string]any{"cwd": f.workspace, "mcpServers": []any{}})["sessionId"].(string)
	f.endpoint.script(textReply("The first is red, the second blue."))
	c.call("session/prompt", map[string]any{
		"sessionId": id,
		"prompt": []any{
			map[string]any{"type": "text", "text": text},
			map[string]any{"type": "image", "mimeType": "image/png", "data": red, "uri": "file:///p/a.png"},
			map[string]any{"type": "image", "mimeType": "image/png", "data": blue, "uri": "file:///p/b.png"},
		},
	})
	check(t, userParts(t, f.endpoint.lastRequest()))

	again := startACP(t, f.config)
	again.call("initialize", map[string]any{"protocolVersion": 1})
	again.call("session/resume", map[string]any{"sessionId": id, "cwd": f.workspace, "mcpServers": []any{}})
	f.endpoint.script(textReply("Blue."))
	again.call("session/prompt", textPrompt(id, "Which one is blue?"))
	check(t, userParts(t, f.endpoint.lastRequest()))
}

// An image block's uri becomes the path the picture is placed by: as it is
// when the text names it that way, decoded when only the decoded form is in
// the text, and nothing for a block with no uri.
func TestPromptTextKeepsEachPicturesPath(t *testing.T) {
	data := base64.StdEncoding.EncodeToString([]byte("x"))
	text, images, err := promptText([]acpContentBlock{
		{Type: "text", Text: "![a](/p/a.png) ![b](/p/my b.png)"},
		{Type: "image", Data: data, URI: "file:///p/a.png"},
		{Type: "image", Data: data, URI: "file:///p/my%20b.png"},
		{Type: "image", Data: data},
	})
	if err != nil {
		t.Fatal(err)
	}
	if text != "![a](/p/a.png) ![b](/p/my b.png)" {
		t.Errorf("text %q", text)
	}
	var got []string
	for _, img := range images {
		got = append(got, img.source)
	}
	if strings.Join(got, "|") != "/p/a.png|/p/my b.png|" {
		t.Errorf("sources %q", got)
	}
}
