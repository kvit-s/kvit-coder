package repl

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kvit-s/kvit-coder/internal/config"
)

func TestFileReferences(t *testing.T) {
	for _, c := range []struct {
		name, text string
		want       []string
	}{
		{"alone", "@AGENTS.md", []string{"AGENTS.md"}},
		{"in a sentence", "See @README.md for the overview and @docs/git.md\nfor git.", []string{"README.md", "docs/git.md"}},
		{"in lists and quotes", "- @a.md\r\n* @b.md\r\n> @c.md\r\n", []string{"a.md", "b.md", "c.md"}},
		{"home and absolute", "@~/notes.md @/etc/rules.md @C:/docs/x.md", []string{"~/notes.md", "/etc/rules.md", "C:/docs/x.md"}},
		{"escaped space", `@my\ notes.md and more`, []string{"my notes.md"}},
		{"inside a word", "mail me@example.com or (@x.md)", nil},
		{"bare @", "@ home @\n", nil},
		{"code span", "Use `@types/node`, ``a ` @b.md`` and @c.md", []string{"c.md"}},
		{"code span over two lines", "Run `npm i\n@types/node` then @c.md", []string{"c.md"}},
		{"unclosed backtick", "a ` tick\n\n@c.md", []string{"c.md"}},
		{"fence", "```sh\n@a.md\n```\n@b.md\n~~~\n@c.md\n```\n~~~\n@d.md", []string{"b.md", "d.md"}},
		{"indented fence", "- step\n\n  ```\n  @a.md\n  ```\n  @b.md", []string{"b.md"}},
		{"longer fence", "````\n```\n@a.md\n```\n````\n@b.md", []string{"b.md"}},
		{"unclosed fence", "@a.md\n```\n@b.md", []string{"a.md"}},
		{"three backticks in a line", "```@a.md``` @b.md", []string{"b.md"}},
		{"comment", "<!-- @a.md\n@b.md -->\n@c.md", []string{"c.md"}},
		{"other letters", "Смотри @правила.md, потом @b.md", []string{"правила.md,", "b.md"}},
	} {
		if got := fileReferences(c.text); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// loadFrom writes files under a new project folder and loads its instructions.
func loadFrom(t *testing.T, files map[string]string, change func(dir string, cfg *config.Config)) (*ProjectInstructions, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "project")
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{}
	cfg.Workspace.Root = dir
	if change != nil {
		change(dir, cfg)
	}
	inst, err := LoadProjectInstructions(cfg, dir)
	if err != nil {
		t.Fatal(err)
	}
	if inst == nil {
		t.Fatal("no instructions loaded")
	}
	return inst, dir
}

func referenced(t *testing.T, inst *ProjectInstructions, dir string) []string {
	t.Helper()
	var names []string
	for _, path := range inst.Referenced {
		name, err := filepath.Rel(dir, path)
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, filepath.ToSlash(name))
	}
	return names
}

func TestInstructionsLoadTheFileTheyPointTo(t *testing.T) {
	inst, dir := loadFrom(t, map[string]string{"CLAUDE.md": "@AGENTS.md\n", "AGENTS.md": "Run the tests.\n"}, nil)
	want := "@AGENTS.md\n\nContents of " + filepath.Join(dir, "AGENTS.md") + ", referred to above as @AGENTS.md:\n\nRun the tests.\n"
	if inst.Content != want {
		t.Errorf("content = %q\nwant %q", inst.Content, want)
	}
	if inst.Path != filepath.Join(dir, "CLAUDE.md") || len(inst.Skipped) != 0 {
		t.Errorf("path %q, skipped %q", inst.Path, inst.Skipped)
	}
}

func TestInstructionsFollowReferences(t *testing.T) {
	for _, c := range []struct {
		name  string
		files map[string]string
		want  []string
		skip  string // part of the one line saying what was left out
	}{
		{"from the folder of the file that names them",
			map[string]string{"CLAUDE.md": "@docs/a.md", "docs/a.md": "@b.md @../c.md", "docs/b.md": "b", "c.md": "c", "b.md": "not this one"},
			[]string{"docs/a.md", "docs/b.md", "c.md"}, ""},
		{"once each, in a circle too",
			map[string]string{"CLAUDE.md": "@a.md @a.md", "a.md": "@b.md @CLAUDE.md", "b.md": "@a.md"},
			[]string{"a.md", "b.md"}, ""},
		{"four deep and no deeper",
			map[string]string{"CLAUDE.md": "@1.md", "1.md": "@2.md", "2.md": "@3.md", "3.md": "@4.md", "4.md": "@5.md", "5.md": "deep"},
			[]string{"1.md", "2.md", "3.md", "4.md"}, "@5.md in 4.md was not loaded: it is more than 4 references deep"},
		{"at the shortest way to them",
			map[string]string{"CLAUDE.md": "@1.md @x.md", "1.md": "@2.md", "2.md": "@3.md", "3.md": "@4.md", "4.md": "@5.md", "x.md": "@5.md", "5.md": "near"},
			[]string{"1.md", "x.md", "2.md", "5.md", "3.md", "4.md"}, ""},
		{"with a full stop after them",
			map[string]string{"CLAUDE.md": "Read @a.md. Then @b.md, please.", "a.md": "a", "b.md": "b"},
			[]string{"a.md", "b.md"}, ""},
		{"and nothing that is no file",
			map[string]string{"CLAUDE.md": "Ask @someone about @docs or @missing.md", "docs/a.md": "a"}, nil, ""},
		{"but not a file that is no text",
			map[string]string{"CLAUDE.md": "@logo.png", "logo.png": "\x89PNG\x00"}, nil, "not a text file"},
		{"but not a very large one",
			map[string]string{"CLAUDE.md": "@data.txt", "data.txt": strings.Repeat("x", maxReferencedBytes+1)}, nil, "larger than 256 KB"},
	} {
		t.Run(c.name, func(t *testing.T) {
			inst, dir := loadFrom(t, c.files, nil)
			if got := referenced(t, inst, dir); !slices.Equal(got, c.want) {
				t.Errorf("loaded %q, want %q", got, c.want)
			}
			if c.skip == "" && len(inst.Skipped) != 0 || c.skip != "" && (len(inst.Skipped) != 1 || !strings.Contains(inst.Skipped[0], c.skip)) {
				t.Errorf("skipped %q, want %q", inst.Skipped, c.skip)
			}
			if c.want == nil && inst.Content != c.files["CLAUDE.md"] {
				t.Errorf("content changed to %q", inst.Content)
			}
		})
	}
}

// A file outside the project is sent to the model only where the config names
// it, whatever path_safety_mode says and however the project reaches it.
func TestInstructionsLeaveOutFilesOutsideTheProject(t *testing.T) {
	const secret = "the private text"
	outside := func(dir string) string { return filepath.Join(filepath.Dir(dir), "private.md") }
	write := func(t *testing.T, dir string) {
		if err := os.WriteFile(outside(dir), []byte(secret), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name   string
		text   string
		change func(t *testing.T, dir string, cfg *config.Config)
		loaded bool
	}{
		{"relative", "@../private.md", nil, false},
		{"path_safety_mode allow", "@../private.md", func(_ *testing.T, _ string, cfg *config.Config) {
			cfg.Workspace.PathSafetyMode = "allow"
		}, false},
		{"through a link in the project", "@link.md", func(t *testing.T, dir string, _ *config.Config) {
			if err := os.Symlink(outside(dir), filepath.Join(dir, "link.md")); err != nil {
				t.Skip("no symbolic links here:", err)
			}
		}, false},
		{"in allowed_read_paths", "@../private.md", func(_ *testing.T, dir string, cfg *config.Config) {
			cfg.Workspace.AllowedReadPaths = []string{outside(dir)}
		}, true},
		{"allowed and denied", "@../private.md", func(_ *testing.T, dir string, cfg *config.Config) {
			cfg.Workspace.AllowedReadPaths = []string{filepath.Dir(dir)}
			cfg.Workspace.DeniedPaths = []string{outside(dir)}
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			inst, _ := loadFrom(t, map[string]string{"CLAUDE.md": c.text}, func(dir string, cfg *config.Config) {
				write(t, dir)
				if c.change != nil {
					c.change(t, dir, cfg)
				}
			})
			if got := strings.Contains(inst.Content, secret); got != c.loaded {
				t.Errorf("loaded = %v, want %v", got, c.loaded)
			}
			if got := len(inst.Skipped) == 1 && strings.Contains(inst.Skipped[0], "outside the project"); got == c.loaded {
				t.Errorf("skipped %q", inst.Skipped)
			}
		})
	}
}

// A project reached through a symbolic link is still the project.
func TestInstructionsFollowReferencesInALinkedProject(t *testing.T) {
	inst, _ := loadFrom(t, map[string]string{"CLAUDE.md": "@a.md", "a.md": "rules"}, func(dir string, cfg *config.Config) {
		link := filepath.Join(filepath.Dir(dir), "link")
		if err := os.Symlink(dir, link); err != nil {
			t.Skip("no symbolic links here:", err)
		}
		cfg.Workspace.Root = link
	})
	if !strings.Contains(inst.Content, "rules") {
		t.Errorf("a.md was not loaded: %q", inst.Skipped)
	}
}
