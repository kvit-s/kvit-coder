package llm

import (
	"sort"
	"strings"
)

// messagePart is one piece of a message as it goes on the wire: a run of its
// text, or one of its pictures.
type messagePart struct {
	text  string
	image *ImagePart
}

// inPlace splits a message into its text and its pictures in the order the
// model should read them. A picture whose Source the text names goes right
// after the line that first names it, so a message written as a picture, a
// paragraph about it, the next picture and a paragraph about that one reaches
// the model in that order. Pictures on the same line keep the order the line
// names them in. A picture with no Source, or one the text does not name,
// follows the text, which is where every picture went before Source existed,
// so a session written then is sent as it was.
//
// The text parts put together are the message's text: it is cut at the end
// of a line, after its newline, and nothing is dropped but a part that is
// only white space, which Anthropic's endpoint refuses as a text block.
func inPlace(content string, imgs []ImagePart) []messagePart {
	type placed struct {
		cut, at, i int
	}
	var places []placed
	var after []int
	for i := range imgs {
		at := nameIndex(content, imgs[i].Source)
		if at < 0 {
			after = append(after, i)
			continue
		}
		cut := len(content)
		if nl := strings.IndexByte(content[at:], '\n'); nl >= 0 {
			cut = at + nl + 1
		}
		places = append(places, placed{cut: cut, at: at, i: i})
	}
	sort.SliceStable(places, func(a, b int) bool {
		if places[a].cut != places[b].cut {
			return places[a].cut < places[b].cut
		}
		return places[a].at < places[b].at
	})

	parts := make([]messagePart, 0, 2*len(imgs)+1)
	addText := func(s string) {
		if strings.TrimSpace(s) != "" {
			parts = append(parts, messagePart{text: s})
		}
	}
	from := 0
	for _, p := range places {
		if p.cut > from {
			addText(content[from:p.cut])
			from = p.cut
		}
		parts = append(parts, messagePart{image: &imgs[p.i]})
	}
	addText(content[from:])
	for _, i := range after {
		parts = append(parts, messagePart{image: &imgs[i]})
	}
	return parts
}

// FirstNamed is whichever of names content names first, as nameIndex finds
// them, or "" when it names none. A caller that knows a picture by more than
// one name, such as kvit-coder's -image files, which are [image1], [image2]
// and so on as well as their paths, picks the picture's Source with it.
func FirstNamed(content string, names ...string) string {
	best, at := "", -1
	for _, name := range names {
		if i := nameIndex(content, name); i >= 0 && (at < 0 || i < at) {
			best, at = name, i
		}
	}
	return best
}

// nameIndex is where content first names path as a whole path, or -1. A match
// that is part of a longer path does not count: /p/a.png is not named by
// /q/p/a.png or by /p/a.png.bak, while it is named by (/p/a.png), by
// file:///p/a.png and by a sentence ending "/p/a.png.". A label such as
// [image1] is matched the same way, so it is not named by [image10].
func nameIndex(content, path string) int {
	if path == "" {
		return -1
	}
	for from := 0; from < len(content); {
		i := strings.Index(content[from:], path)
		if i < 0 {
			return -1
		}
		at := from + i
		end := at + len(path)
		before := at == 0 || !pathByte(content[at-1]) && content[at-1] != '.' ||
			strings.HasSuffix(content[:at], "file://")
		afterOK := end == len(content) || !pathByte(content[end]) &&
			!(content[end] == '.' && end+1 < len(content) && pathByte(content[end+1]))
		if before && afterOK {
			return at
		}
		from = at + 1
	}
	return -1
}

// pathByte reports whether b can continue a file path: a letter, a digit, or
// one of the separators and punctuation file names are made of. '.' is left
// to the caller, since it also ends a sentence.
func pathByte(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	case b == '_', b == '-', b == '/', b == '\\', b == '~', b >= 0x80:
		return true
	}
	return false
}
