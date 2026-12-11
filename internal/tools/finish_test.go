package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kvit-s/kvit-coder/internal/config"
)

func TestFinishRecordsTheSummary(t *testing.T) {
	ctx := NewToolContext()
	tool := NewFinishTool(&config.Config{}, ctx)
	if _, ok := ctx.Finished(); ok {
		t.Fatal("finished before Finish was called")
	}
	if _, err := tool.Call(context.Background(), json.RawMessage(`{"summary": "  "}`)); err == nil {
		t.Error("an empty summary was accepted")
	}
	if _, ok := ctx.Finished(); ok {
		t.Error("a refused call counted as finishing")
	}
	if _, err := tool.Call(context.Background(), json.RawMessage(`{"summary": "Wrote report.md."}`)); err != nil {
		t.Fatal(err)
	}
	if got, ok := ctx.Finished(); !ok || got != "Wrote report.md." {
		t.Errorf("Finished() = %q, %v", got, ok)
	}
}

// The section names the reply that ends the turn as stopped: the one after the
// last nudge.
func TestFinishPromptFollowsTheNudgeLimit(t *testing.T) {
	cfg := &config.Config{}
	one := 1
	cfg.Agent.UnfinishedNudges = &one
	if s := NewFinishTool(cfg, NewToolContext()).ShortPromptSection(); !strings.Contains(s, "after 2 such replies in a row") {
		t.Errorf("section does not follow agent.unfinished_nudges:\n%s", s)
	}
}

// Finish is registered only under --until-done, and a subagent child never
// inherits the mode, since it has no Finish to end on.
func TestFinishOnlyUnderUntilDone(t *testing.T) {
	cfg := newTestConfig()
	if SetupRegistry(SetupConfig{Cfg: cfg}).IsEnabled("Finish") {
		t.Error("Finish is registered without --until-done")
	}
	cfg.Agent.UntilDone = true
	if !SetupRegistry(SetupConfig{Cfg: cfg}).IsEnabled("Finish") {
		t.Error("Finish is not registered under --until-done")
	}
	if FloorChildConfig(cfg, 10).Agent.UntilDone {
		t.Error("a subagent child inherited --until-done")
	}
	if !cfg.Agent.UntilDone {
		t.Error("making the child's config changed the parent's")
	}
}
