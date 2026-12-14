package repl

import (
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/kvit-s/kvit-coder/internal/llm"
)

func writePNG(t *testing.T, path string, c color.RGBA) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			img.Set(x, y, c)
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}

func TestNamedPromptImages(t *testing.T) {
	text := "First [image1]\nabout it.\nThen @shots/b.png\nabout that.\nAnd [image3]? no, shots/c.png."
	got := namedPromptImages(text, []string{"/tmp/kvit-coder-paste-1.png", "shots/b.png", "shots/c.png", "shots/d.png"})
	want := []string{"[image1]", "shots/b.png", "[image3]", ""}
	for i, w := range want {
		if got[i].Source != w {
			t.Errorf("image %d named %q, want %q", i+1, got[i].Source, w)
		}
	}
}

// A headless turn with -image files, as kcu runs one: a pasted picture the
// text calls [image1] and a file attached as @path. Each picture reaches the
// model with the name the text used for it, and the session keeps the name,
// so a later turn sends the pictures in the same places.
func TestRunExecNamesItsPictures(t *testing.T) {
	model := &strictModel{}
	runner, sess, cfg, writer, _ := turnFixture(t, model)
	dir := t.TempDir()
	pasted := filepath.Join(dir, "kvit-coder-paste-1.png")
	attached := filepath.Join(dir, "b.png")
	writePNG(t, pasted, color.RGBA{255, 0, 0, 255})
	writePNG(t, attached, color.RGBA{0, 0, 255, 255})

	text := "Look at [image1]\nabout the first.\n@" + attached + "\nabout the second."
	RunExec(context.Background(), runner, writer, cfg, "system", text, true, sess, nil, []string{pasted, attached})

	check := func(msgs []llm.Message) {
		t.Helper()
		for _, m := range msgs {
			if m.Role != llm.RoleUser || len(m.Images) == 0 {
				continue
			}
			if len(m.Images) != 2 || m.Images[0].Source != "[image1]" || m.Images[1].Source != attached {
				t.Errorf("pictures %+v, want [image1] then %s", m.Images, attached)
			}
			return
		}
		t.Errorf("no user message with pictures in %+v", msgs)
	}
	if len(model.requests) == 0 {
		t.Fatal("the model was not asked")
	}
	check(model.requests[0])
	history, err := sess.Load()
	if err != nil {
		t.Fatal(err)
	}
	check(history)
}
