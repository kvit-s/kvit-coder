package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// Write saves into a temporary file and renames it over the target, and
// os.CreateTemp makes that file readable by its owner only. These tests pin
// that the rename does not carry those permissions onto the user's file: a
// created file gets newFileMode, and an overwritten one keeps what it had.

func skipWithoutUnixModes(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows files have only a read-only bit, not Unix permissions")
	}
}

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return info.Mode().Perm()
}

func TestWriteGivesANewFileTheDefaultMode(t *testing.T) {
	skipWithoutUnixModes(t)
	cfg := writeToolConfig(t, false)
	path := filepath.Join(cfg.Workspace.Root, "hello.txt")

	callWrite(t, NewWriteFileTool(cfg, NewToolContext()), path, "hello\n")

	if got := fileMode(t, path); got != newFileMode {
		t.Errorf("new file has mode %o, want %o", got, newFileMode)
	}
}

func TestWriteKeepsTheModeOfAFileItOverwrites(t *testing.T) {
	skipWithoutUnixModes(t)
	cfg := writeToolConfig(t, false)
	path := filepath.Join(cfg.Workspace.Root, "run.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho old\n"), 0755); err != nil {
		t.Fatalf("seed the file: %v", err)
	}
	if err := os.Chmod(path, 0755); err != nil { // os.WriteFile's mode is subject to umask
		t.Fatalf("chmod the seed: %v", err)
	}

	callWrite(t, NewWriteFileTool(cfg, NewToolContext()), path, "#!/bin/sh\necho new\n")

	if got := fileMode(t, path); got != 0755 {
		t.Errorf("overwritten script has mode %o, want it to keep 755", got)
	}
}

func TestWriteConfirmKeepsTheModeOfAFileItOverwrites(t *testing.T) {
	skipWithoutUnixModes(t)
	cfg := writeToolConfig(t, true)
	path := filepath.Join(cfg.Workspace.Root, "run.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho old\n"), 0755); err != nil {
		t.Fatalf("seed the file: %v", err)
	}
	if err := os.Chmod(path, 0755); err != nil {
		t.Fatalf("chmod the seed: %v", err)
	}

	toolCtx := NewToolContext()
	if m := callWrite(t, NewWriteFileTool(cfg, toolCtx), path, "#!/bin/sh\necho new\n"); m["status"] != "pending_confirmation" {
		t.Fatalf("the overwrite was not staged with preview_mode on: %v", m)
	}
	if _, err := NewConfirmWriteTool(cfg, toolCtx).Call(context.Background(), json.RawMessage(`{}`)); err != nil {
		t.Fatalf("Write.confirm: %v", err)
	}

	if got := fileMode(t, path); got != 0755 {
		t.Errorf("script overwritten through Write.confirm has mode %o, want it to keep 755", got)
	}
}
