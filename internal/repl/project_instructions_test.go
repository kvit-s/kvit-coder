package repl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kvit-s/kvit-coder/internal/config"
	"github.com/kvit-s/kvit-coder/internal/llm"
)

func TestLoadProjectInstructionsDefaultCLAUDEMD(t *testing.T) {
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "CLAUDE.md")
	if err := os.WriteFile(path, []byte("Use project conventions.\n"), 0644); err != nil {
		t.Fatalf("write CLAUDE.md: %v", err)
	}

	inst, err := LoadProjectInstructions(&config.Config{}, tmpDir)
	if err != nil {
		t.Fatalf("LoadProjectInstructions() error = %v", err)
	}
	if inst == nil {
		t.Fatal("LoadProjectInstructions() = nil, want instructions")
	}
	if inst.Path != path {
		t.Errorf("Path = %q, want %q", inst.Path, path)
	}
	if inst.Content != "Use project conventions.\n" {
		t.Errorf("Content = %q", inst.Content)
	}
}

func TestLoadProjectInstructionsCustomPath(t *testing.T) {
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "AGENTS.md")
	if err := os.WriteFile(path, []byte("Use AGENTS instructions."), 0644); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}

	cfg := &config.Config{}
	cfg.Agent.ProjectInstructions.Path = "AGENTS.md"

	inst, err := LoadProjectInstructions(cfg, tmpDir)
	if err != nil {
		t.Fatalf("LoadProjectInstructions() error = %v", err)
	}
	if inst == nil {
		t.Fatal("LoadProjectInstructions() = nil, want instructions")
	}
	if inst.Path != path {
		t.Errorf("Path = %q, want %q", inst.Path, path)
	}
}

// With no path configured, AGENTS.md is read only where there is no CLAUDE.md
// with something in it, and a configured path never falls back to it.
func TestLoadProjectInstructionsFallsBackToAgentsMD(t *testing.T) {
	for _, c := range []struct {
		name  string
		files map[string]string
		path  string // agent.project_instructions.path
		want  string // the file read, empty for none
	}{
		{"only AGENTS.md", map[string]string{"AGENTS.md": "agents"}, "", "AGENTS.md"},
		{"both", map[string]string{"AGENTS.md": "agents", "CLAUDE.md": "claude"}, "", "CLAUDE.md"},
		{"empty CLAUDE.md", map[string]string{"AGENTS.md": "agents", "CLAUDE.md": " \n"}, "", "AGENTS.md"},
		{"both empty", map[string]string{"AGENTS.md": "", "CLAUDE.md": ""}, "", ""},
		{"neither", nil, "", ""},
		{"CLAUDE.md configured and missing", map[string]string{"AGENTS.md": "agents"}, "CLAUDE.md", ""},
		{"another file configured and missing", map[string]string{"AGENTS.md": "agents", "CLAUDE.md": "claude"}, "RULES.md", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, content := range c.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
					t.Fatal(err)
				}
			}
			cfg := &config.Config{}
			cfg.Agent.ProjectInstructions.Path = c.path

			inst, err := LoadProjectInstructions(cfg, dir)
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			if inst != nil {
				got = filepath.Base(inst.Path)
				if inst.Content != c.files[got] {
					t.Errorf("content = %q, want that of %s", inst.Content, got)
				}
			}
			if got != c.want {
				t.Errorf("read %q, want %q", got, c.want)
			}
		})
	}
}

func TestLoadProjectInstructionsDisabled(t *testing.T) {
	tmpDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmpDir, "CLAUDE.md"), []byte("Do not load."), 0644); err != nil {
		t.Fatalf("write CLAUDE.md: %v", err)
	}

	enabled := false
	cfg := &config.Config{}
	cfg.Agent.ProjectInstructions.Enabled = &enabled

	inst, err := LoadProjectInstructions(cfg, tmpDir)
	if err != nil {
		t.Fatalf("LoadProjectInstructions() error = %v", err)
	}
	if inst != nil {
		t.Fatalf("LoadProjectInstructions() = %#v, want nil", inst)
	}
}

func TestPromptWithProjectInstructionsAndStrip(t *testing.T) {
	inst := &ProjectInstructions{
		Path:    "/repo/CLAUDE.md",
		Content: "Use project conventions.",
	}

	prompt := promptWithProjectInstructions("Refactor auth.", inst)
	if !strings.Contains(prompt, "Use project conventions.") {
		t.Fatalf("prompt missing instructions: %q", prompt)
	}
	if !strings.HasSuffix(prompt, "Refactor auth.") {
		t.Fatalf("prompt should end with user request: %q", prompt)
	}

	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: "system"},
		{Role: llm.RoleUser, Content: prompt},
		{Role: llm.RoleAssistant, Content: "done"},
	}
	stripped := stripProjectInstructions(messages, inst)
	if stripped[1].Content != "Refactor auth." {
		t.Errorf("stripped user content = %q", stripped[1].Content)
	}
	if messages[1].Content == "Refactor auth." {
		t.Error("stripProjectInstructions mutated input messages")
	}
}
