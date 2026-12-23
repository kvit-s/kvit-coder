package repl

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kvit-s/kvit-coder/internal/config"
)

// A project instructions file may name others as @path, the way Claude Code
// reads them (https://code.claude.com/docs/en/memory): anywhere in a line, a
// relative path counting from the file that names it, up to four files deep,
// and not inside code. A CLAUDE.md holding only "@AGENTS.md" is the common use.
//
// Claude Code asks before it reads one outside the project. Here nobody may be
// there to ask, so such a file is left out and the run says so. That holds
// under --yolo too: the text goes to the model before it has asked for
// anything, and a repository somebody else wrote could name a private file.

const (
	// maxReferenceDepth is how many references may lead from the instructions
	// file to another file.
	maxReferenceDepth = 4
	// maxReferencedBytes bounds one referenced file. Instructions are far
	// shorter, and a data file named by mistake would be sent on every turn.
	maxReferencedBytes = 256 << 10
)

// addReferencedFiles appends to the instructions the text of each file they
// refer to, once each, and records the ones left out. It goes level by level,
// so a file is counted at the fewest references that lead to it.
func (p *ProjectInstructions) addReferencedFiles(cfg *config.Config) {
	type file struct {
		path, text string
		depth      int // how many references led here
	}
	var out strings.Builder
	out.WriteString(strings.TrimRight(p.Content, "\r\n"))
	seen := map[string]bool{realPath(p.Path): true}

	for queue := []file{{p.Path, p.Content, 0}}; len(queue) > 0; queue = queue[1:] {
		from := queue[0]
		for _, ref := range fileReferences(from.text) {
			path, info := findReference(from.path, ref)
			if info == nil || seen[realPath(path)] {
				continue // not a file, such as an @name, or already there
			}
			seen[realPath(path)] = true

			text, refused := "", ""
			switch {
			case !cfg.ReadableWithoutAsking(path):
				refused = "it is outside the project and not in allowed_read_paths"
			case from.depth == maxReferenceDepth:
				refused = fmt.Sprintf("it is more than %d references deep", maxReferenceDepth)
			case info.Size() > maxReferencedBytes:
				refused = fmt.Sprintf("it is larger than %d KB", maxReferencedBytes>>10)
			default:
				data, err := os.ReadFile(path)
				if err != nil {
					refused = err.Error()
				} else if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
					refused = "it is not a text file"
				}
				text = strings.TrimRight(string(data), "\r\n")
			}
			if refused != "" {
				p.Skipped = append(p.Skipped, fmt.Sprintf("@%s in %s was not loaded: %s", ref, filepath.Base(from.path), refused))
				continue
			}
			if strings.TrimSpace(text) == "" {
				continue
			}
			p.Referenced = append(p.Referenced, path)
			fmt.Fprintf(&out, "\n\nContents of %s, referred to above as @%s:\n\n%s", path, ref, text)
			queue = append(queue, file{path, text, from.depth + 1})
		}
	}
	if len(p.Referenced) > 0 {
		p.Content = out.String() + "\n"
	}
}

// findReference returns the file a reference in the file from names, with a
// nil info when there is none. The punctuation that ends a sentence is dropped
// when only the path without it exists.
func findReference(from, ref string) (string, os.FileInfo) {
	for _, name := range []string{ref, strings.TrimRight(ref, ".,;:!?)]}\"'")} {
		if name == "" {
			continue
		}
		path := config.ExpandHome(name)
		if !filepath.IsAbs(path) {
			path = filepath.Join(filepath.Dir(from), path)
		}
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return filepath.Clean(path), info
		}
	}
	return "", nil
}

// realPath is path with its symbolic links followed, or path itself where
// they cannot be.
func realPath(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	return path
}

// fileReferences returns what follows each @ that starts a word in a Markdown
// text, in order, leaving out code spans, fenced code blocks and comments. A
// space in a path is written "\ ".
func fileReferences(text string) []string {
	var refs []string
	lineStart, wordStart := true, true
	for i := 0; i < len(text); {
		rest := text[i:]
		if lineStart {
			lineStart = false
			if n := fencedBlock(rest); n > 0 {
				i += n
				lineStart, wordStart = true, true
				continue
			}
		}
		switch {
		case strings.HasPrefix(rest, "<!--") && strings.Contains(rest, "-->"):
			i += strings.Index(rest, "-->") + len("-->")
			wordStart = true
			continue
		case rest[0] == '`':
			i += codeSpan(rest)
			wordStart = false
			continue
		case rest[0] == '@' && wordStart:
			ref, n := referencePath(rest[1:])
			if ref != "" {
				refs = append(refs, ref)
			}
			i += 1 + n
			wordStart = false
			continue
		}
		r, size := utf8.DecodeRuneInString(rest)
		wordStart = unicode.IsSpace(r)
		lineStart = r == '\n'
		i += size
	}
	return refs
}

// referencePath reads a path up to the first space with no backslash before
// it, and returns it with how many bytes it took.
func referencePath(s string) (string, int) {
	var path strings.Builder
	for i := 0; i < len(s); {
		if strings.HasPrefix(s[i:], `\ `) {
			path.WriteByte(' ')
			i += 2
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if unicode.IsSpace(r) {
			return path.String(), i
		}
		path.WriteString(s[i : i+size])
		i += size
	}
	return path.String(), len(s)
}

// codeSpan returns the length of the code span s starts with, or of its
// backticks alone when nothing in the same paragraph closes it.
func codeSpan(s string) int {
	open := len(s) - len(strings.TrimLeft(s, "`"))
	paragraph := s
	if end := strings.Index(s, "\n\n"); end >= 0 {
		paragraph = s[:end]
	}
	for i := open; i < len(paragraph); {
		if paragraph[i] != '`' {
			i++
			continue
		}
		run := len(paragraph[i:]) - len(strings.TrimLeft(paragraph[i:], "`"))
		i += run
		if run == open {
			return i
		}
	}
	return open
}

// fencedBlock returns the length of the fenced code block s starts with, zero
// when its first line opens none. One that is never closed runs to the end.
func fencedBlock(s string) int {
	first, _, _ := strings.Cut(s, "\n")
	mark := strings.TrimLeft(first, " \t>")
	if !strings.HasPrefix(mark, "```") && !strings.HasPrefix(mark, "~~~") {
		return 0
	}
	fence := mark[:len(mark)-len(strings.TrimLeft(mark, mark[:1]))]
	if fence[0] == '`' && strings.Contains(mark[len(fence):], "`") {
		return 0 // a code span on one line
	}
	for n := len(first) + 1; n < len(s); {
		line, _, _ := strings.Cut(s[n:], "\n")
		n += len(line) + 1
		end := strings.TrimSpace(strings.TrimLeft(line, " \t>"))
		if len(end) >= len(fence) && strings.Trim(end, fence[:1]) == "" {
			return min(n, len(s))
		}
	}
	return len(s)
}
