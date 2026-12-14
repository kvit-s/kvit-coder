package llm

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

// The message Kvit Works sends: two pictures, each followed by a paragraph
// about it, with the pictures named by path in the text.
const twoPictures = "First ![pasted image|320](/p/a.png)\nabout a.\n![pasted image|200](/p/b.png)\nabout b.\n"

func picture(source, pixels string) ImagePart {
	return ImagePart{MediaType: "image/png", Source: source, Data: []byte(pixels)}
}

// describe writes parts as one line a test can compare: text as it is, a
// picture as [pixels].
func describe(parts []messagePart) string {
	var b strings.Builder
	for _, p := range parts {
		if p.image != nil {
			b.WriteString("[" + string(p.image.Data) + "]")
			continue
		}
		b.WriteString(p.text)
	}
	return b.String()
}

func TestInPlacePutsEachPictureAfterTheLineThatNamesIt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
		images  []ImagePart
		want    string
	}{
		{
			name:    "each after its line",
			content: twoPictures,
			images:  []ImagePart{picture("/p/a.png", "A"), picture("/p/b.png", "B")},
			want:    "First ![pasted image|320](/p/a.png)\n[A]about a.\n![pasted image|200](/p/b.png)\n[B]about b.\n",
		},
		{
			name:    "order of the text, not of the blocks",
			content: twoPictures,
			images:  []ImagePart{picture("/p/b.png", "B"), picture("/p/a.png", "A")},
			want:    "First ![pasted image|320](/p/a.png)\n[A]about a.\n![pasted image|200](/p/b.png)\n[B]about b.\n",
		},
		{
			name:    "no source follows the text",
			content: twoPictures,
			images:  []ImagePart{picture("", "X"), picture("/p/b.png", "B")},
			want:    "First ![pasted image|320](/p/a.png)\nabout a.\n![pasted image|200](/p/b.png)\n[B]about b.\n[X]",
		},
		{
			name:    "a source the text does not name follows the text",
			content: twoPictures,
			images:  []ImagePart{picture("/p/c.png", "C"), picture("/p/a.png", "A")},
			want:    "First ![pasted image|320](/p/a.png)\n[A]about a.\n![pasted image|200](/p/b.png)\nabout b.\n[C]",
		},
		{
			name:    "last line without a newline",
			content: "look ![x](/p/a.png)",
			images:  []ImagePart{picture("/p/a.png", "A")},
			want:    "look ![x](/p/a.png)[A]",
		},
		{
			name:    "two on one line keep the line's order",
			content: "![x](/p/b.png) ![y](/p/a.png)\nboth.",
			images:  []ImagePart{picture("/p/a.png", "A"), picture("/p/b.png", "B")},
			want:    "![x](/p/b.png) ![y](/p/a.png)\n[B][A]both.",
		},
		{
			name:    "named twice, placed at the first",
			content: "![x](/p/a.png)\nsee /p/a.png again\n",
			images:  []ImagePart{picture("/p/a.png", "A")},
			want:    "![x](/p/a.png)\n[A]see /p/a.png again\n",
		},
		{
			name:    "white space between pictures is not a text part",
			content: "![x](/p/a.png)\n\n![y](/p/b.png)\n",
			images:  []ImagePart{picture("/p/a.png", "A"), picture("/p/b.png", "B")},
			want:    "![x](/p/a.png)\n[A]\n![y](/p/b.png)\n[B]",
		},
		{
			name:    "pictures only",
			content: "",
			images:  []ImagePart{picture("/p/a.png", "A"), picture("", "B")},
			want:    "[A][B]",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := describe(inPlace(tc.content, tc.images)); got != tc.want {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestNameIndexMatchesWholePaths(t *testing.T) {
	for _, tc := range []struct {
		content, path string
		want          int
	}{
		{"(/p/a.png)", "/p/a.png", 1},
		{"see /p/a.png.", "/p/a.png", 4},
		{"see /p/a.png, then", "/p/a.png", 4},
		{"/q/p/a.png", "/p/a.png", -1},
		{"/p/a.png.bak", "/p/a.png", -1},
		{"/p/a.pngx", "/p/a.png", -1},
		{"/p/a.png.bak and (/p/a.png)", "/p/a.png", 18},
		{`![x](C:\Users\k\a.png)`, `C:\Users\k\a.png`, 5},
		{"dropped file:///p/a.png", "/p/a.png", 15},
		{"see [image10] and [image1].", "[image1]", 18},
		{"see [image1]s", "[image1]", -1},
		{"anything", "", -1},
	} {
		if got := nameIndex(tc.content, tc.path); got != tc.want {
			t.Errorf("nameIndex(%q, %q) = %d, want %d", tc.content, tc.path, got, tc.want)
		}
	}
}

// Every protocol sends the pictures where inPlace puts them.
func TestWireMessagesPutPicturesInPlace(t *testing.T) {
	m := Message{Role: RoleUser, Content: twoPictures, Images: []ImagePart{picture("/p/a.png", "A"), picture("/p/b.png", "B")}}
	a := base64.StdEncoding.EncodeToString([]byte("A"))
	b := base64.StdEncoding.EncodeToString([]byte("B"))
	want := []string{"First ![pasted image|320](/p/a.png)\n", a, "about a.\n![pasted image|200](/p/b.png)\n", b, "about b.\n"}

	check := func(t *testing.T, got []string) {
		t.Helper()
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("parts %q\nwant  %q", got, want)
		}
	}
	t.Run("chat completions", func(t *testing.T) {
		var got []string
		for _, p := range toChatWireMessage(m).Content.([]chatContentPart) {
			if p.ImageURL != nil {
				got = append(got, strings.TrimPrefix(p.ImageURL.URL, "data:image/png;base64,"))
			} else {
				got = append(got, p.Text)
			}
		}
		check(t, got)
	})
	t.Run("responses", func(t *testing.T) {
		var got []string
		for _, p := range toResponsesContent(m).([]responsesInputImagePart) {
			if p.Type == "input_image" {
				got = append(got, strings.TrimPrefix(p.ImageURL, "data:image/png;base64,"))
			} else {
				got = append(got, p.Text)
			}
		}
		check(t, got)
	})
	t.Run("messages", func(t *testing.T) {
		var got []string
		for _, p := range userBlocks(m) {
			if p.Source != nil {
				got = append(got, p.Source.Data)
			} else {
				got = append(got, p.Text)
			}
		}
		check(t, got)
	})
}

// A history line written before pictures had a source still decodes, and its
// pictures follow the text as they did; a line written now keeps the source.
func TestImageSourceInTheHistory(t *testing.T) {
	old := `{"role":"user","content":"` + strings.ReplaceAll(twoPictures, "\n", `\n`) + `","images":[{"path":"/tmp/a.png","media_type":"image/png"}]}`
	var m Message
	if err := json.Unmarshal([]byte(old), &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Images) != 1 || m.Images[0].Source != "" {
		t.Fatalf("images %+v", m.Images)
	}
	m.Images[0].Data = []byte("A")
	if got := describe(inPlace(m.Content, m.Images)); got != twoPictures+"[A]" {
		t.Errorf("an old line's picture went to %q", got)
	}

	line, err := json.Marshal(Message{Role: RoleUser, Content: "x", Images: []ImagePart{{Path: "/tmp/a.png", Source: "/p/a.png"}}})
	if err != nil {
		t.Fatal(err)
	}
	var back Message
	if err := json.Unmarshal(line, &back); err != nil {
		t.Fatal(err)
	}
	if back.Images[0].Source != "/p/a.png" {
		t.Errorf("source after a round trip: %q (%s)", back.Images[0].Source, line)
	}
}

func TestFirstNamedPicksTheEarliestName(t *testing.T) {
	text := "compare @shots/b.png\nwith [image1]\n"
	if got := FirstNamed(text, "[image1]", "shots/a.png"); got != "[image1]" {
		t.Errorf("got %q, want the label", got)
	}
	if got := FirstNamed(text, "[image2]", "shots/b.png"); got != "shots/b.png" {
		t.Errorf("got %q, want the path", got)
	}
	if got := FirstNamed("[image2] then shots/b.png", "[image2]", "shots/b.png"); got != "[image2]" {
		t.Errorf("got %q, want the label, which comes first", got)
	}
	if got := FirstNamed(text, "[image3]", "shots/c.png"); got != "" {
		t.Errorf("got %q, want nothing", got)
	}
}
