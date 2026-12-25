package tools

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// Both shell tools tell the model the limits in force, not figures of their own.
func TestShellToolsGiveTheTimeoutsInForce(t *testing.T) {
	tempMgr := NewTempFileManager(os.TempDir())
	defer tempMgr.CleanupAll()
	for _, limits := range [][2]int{{120, 600}, {86400, 86400}} {
		cfg := newTestConfig()
		cfg.Tools.Shell.DefaultTimeout, cfg.Tools.Shell.MaxTimeout = limits[0], limits[1]
		reg := SetupRegistry(SetupConfig{Cfg: cfg, TempFileMgr: tempMgr, ToolCtx: NewToolContext()})
		for _, name := range []string{"Shell", "Shell.advanced"} {
			props := reg.Get(name).JSONSchema()["properties"].(map[string]any)
			got := props["timeout"].(map[string]any)["description"].(string)
			if want := fmt.Sprintf("(default: %d, max: %d)", limits[0], limits[1]); !strings.Contains(got, want) {
				t.Errorf("%s describes its timeout as %q, want %s", name, got, want)
			}
		}
	}
}

// The hint never names a timeout above the maximum, and does not suggest
// another try when the command already had the longest one.
func TestTimeoutHintStaysWithinTheMaximum(t *testing.T) {
	for _, tc := range []struct {
		timeout, max int
		want         string
	}{
		{120, 600, "timeout=240"},
		{300, 600, "timeout=600"},
		{400, 600, "timeout=600"},
		{600, 600, ""},
		{86400, 86400, ""},
		// A default above the maximum: a call that asks would get less.
		{1000, 600, ""},
	} {
		hint := timeoutHint(time.Duration(tc.timeout)*time.Second, time.Duration(tc.max)*time.Second)
		if want := fmt.Sprintf("timed out after %ds", tc.timeout); !strings.Contains(hint, want) {
			t.Errorf("%d of %d: %q does not say %q", tc.timeout, tc.max, hint, want)
		}
		if tc.want != "" && !strings.HasSuffix(hint, tc.want) {
			t.Errorf("%d of %d: %q does not suggest %s", tc.timeout, tc.max, hint, tc.want)
		}
		if tc.want == "" && (strings.Contains(hint, "timeout=") || !strings.Contains(hint, fmt.Sprintf("is %ds", tc.max))) {
			t.Errorf("%d of %d: %q should give the maximum and suggest no timeout", tc.timeout, tc.max, hint)
		}
	}
}
