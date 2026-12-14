package repl

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/kvit-s/kvit-coder/internal/config"
	"github.com/kvit-s/kvit-coder/internal/llm"
	"github.com/kvit-s/kvit-coder/internal/session"
	"github.com/kvit-s/kvit-coder/internal/ui"
)

// PromptImage is one picture that comes with a prompt: the file to read it
// from, and the name the prompt's text uses for it, if any. The picture is
// sent right after the line that first uses that name (llm.ImagePart.Source),
// and after the text when it has none. The ACP server names each picture by
// the path in its image block's uri; namedPromptImages names -image files.
type PromptImage struct {
	Path   string
	Source string
}

// namedPromptImages names each -image file by what the prompt calls it: the
// Nth file is [imageN], the label kcu puts in its text for a picture pasted
// or staged with :image and sends as its Nth -image, and it is also its path
// as given, which is how the text names a file attached as @shot.png or
// dropped into the composer. Whichever of the two the prompt uses first is
// the name; a file the prompt names neither way has none.
func namedPromptImages(promptText string, paths []string) []PromptImage {
	out := make([]PromptImage, 0, len(paths))
	for i, p := range paths {
		out = append(out, PromptImage{Path: p, Source: llm.FirstNamed(promptText, ui.ImageLabel(i+1), p)})
	}
	return out
}

// preparePromptImages normalizes each prompt picture into the session's tmp/
// and returns the attachments for the prompt's user message. A file that
// cannot be read is skipped with a warning rather than failing the turn:
// the text prompt is still worth running. Nothing is recorded in the
// read tracker — naming a file is the authorization, and an image read must
// never satisfy the read-before-edit gate.
func preparePromptImages(images []PromptImage, cfg *config.Config, sess *session.Session, writer *ui.Writer, quietMode bool) []llm.ImagePart {
	if len(images) == 0 {
		return nil
	}
	destDir := filepath.Join(os.TempDir(), "kvit-coder-images")
	if sess != nil {
		destDir = sess.TmpDir()
	}
	maxSizeMB, maxDim := 0, 0
	if cfg != nil {
		maxSizeMB = cfg.Tools.Images.MaxSizeMB
		maxDim = cfg.Tools.Images.MaxDimension
	}
	var out []llm.ImagePart
	for _, img := range images {
		part, err := llm.PrepareImage(img.Path, destDir, maxSizeMB, maxDim)
		if err != nil {
			writer.Warn(fmt.Sprintf("skip image %q: %v", img.Path, err))
			continue
		}
		part.Source = img.Source
		out = append(out, part)
		if !quietMode && !session.FromUI() {
			fmt.Fprintf(os.Stderr, "[image%d: %s]\n", len(out), part.Summary())
		}
	}
	return out
}
