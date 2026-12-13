package procutil

import (
	"slices"
	"strings"
	"testing"
)

func TestGitShCandidatesCmdLayout(t *testing.T) {
	got := gitShCandidates(`C:\Program Files\Git\cmd\git.exe`)
	for _, want := range []string{
		`C:\Program Files\Git\usr\bin\sh.exe`,
		`C:\Program Files\Git\bin\sh.exe`,
	} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
}

func TestGitShCandidatesPerUserLayout(t *testing.T) {
	got := gitShCandidates(`C:\Users\amy\AppData\Local\Programs\Git\cmd\git.exe`)
	if !slices.Contains(got, `C:\Users\amy\AppData\Local\Programs\Git\usr\bin\sh.exe`) {
		t.Errorf("missing per-user sh.exe in %q", got)
	}
}

func TestGitShCandidatesBareName(t *testing.T) {
	if got := gitShCandidates(`git.exe`); len(got) != 0 {
		t.Errorf("bare name yielded %q, want nothing", got)
	}
}

func TestShellSearchBasesOrder(t *testing.T) {
	env := map[string]string{
		"ProgramFiles":      `C:\Program Files`,
		"ProgramFiles(x86)": `C:\Program Files (x86)`,
		"ProgramW6432":      `C:\Program Files`,
		"LocalAppData":      `C:\Users\amy\AppData\Local`,
	}
	got := shellSearchBases(func(k string) string { return env[k] })
	want := []string{
		`C:\Program Files`,
		`C:\Program Files (x86)`,
		`C:\Program Files`,
		`C:\Users\amy\AppData\Local\Programs`,
		`C:\Program Files`,
		`C:\Program Files (x86)`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestShellSearchBasesMissingEnv(t *testing.T) {
	got := shellSearchBases(func(string) string { return "" })
	want := []string{`C:\Program Files`, `C:\Program Files (x86)`}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestShellSearchBasesProfileFallback(t *testing.T) {
	got := shellSearchBases(func(k string) string {
		if k == "USERPROFILE" {
			return `C:\Users\amy`
		}
		return ""
	})
	if !slices.Contains(got, `C:\Users\amy\AppData\Local\Programs`) {
		t.Errorf("missing profile-derived base in %q", got)
	}
}

// dirsOf is an isDir that knows only the given directories, in any case.
func dirsOf(dirs ...string) func(string) bool {
	return func(d string) bool {
		for _, e := range dirs {
			if strings.EqualFold(e, d) {
				return true
			}
		}
		return false
	}
}

func TestShellToolDirsGitUsrBin(t *testing.T) {
	isDir := dirsOf(`C:\Program Files\Git\mingw64\bin`, `C:\Program Files\Git\usr\bin`)
	got := shellToolDirs(`C:\Program Files\Git\usr\bin\sh.exe`, isDir)
	want := []string{`C:\Program Files\Git\mingw64\bin`, `C:\Program Files\Git\usr\bin`}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestShellToolDirsGitBin(t *testing.T) {
	isDir := dirsOf(`C:\Git\mingw64\bin`, `C:\Git\usr\bin`, `C:\Git\bin`)
	got := shellToolDirs(`C:\Git\bin\sh.exe`, isDir)
	want := []string{`C:\Git\mingw64\bin`, `C:\Git\usr\bin`, `C:\Git\bin`}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestShellToolDirsKeepsOnlyWhatExists(t *testing.T) {
	// Cygwin has no usr\bin or mingw64 beside its bin.
	got := shellToolDirs(`C:\cygwin64\bin\sh.exe`, dirsOf(`C:\cygwin64\bin`))
	if !slices.Equal(got, []string{`C:\cygwin64\bin`}) {
		t.Errorf("got %q", got)
	}
	if got := shellToolDirs("sh", dirsOf()); len(got) != 0 {
		t.Errorf("bare name gave %q", got)
	}
}

func TestPrependPathKeepsTheNameAndDropsLaterCopies(t *testing.T) {
	env := []string{
		`=C:=C:\work`,
		`Path=C:\WINDOWS\system32;C:\Program Files\Git\cmd;c:\program files\git\usr\bin\;C:\tools`,
		`HOME=C:\Users\amy`,
	}
	got := prependPath(env, []string{`C:\Program Files\Git\mingw64\bin`, `C:\Program Files\Git\usr\bin`})
	want := []string{
		`=C:=C:\work`,
		`Path=C:\Program Files\Git\mingw64\bin;C:\Program Files\Git\usr\bin;C:\WINDOWS\system32;C:\Program Files\Git\cmd;C:\tools`,
		`HOME=C:\Users\amy`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}
}

func TestPrependPathAddsAMissingPath(t *testing.T) {
	got := prependPath([]string{`HOME=C:\Users\amy`}, []string{`C:\Git\usr\bin`})
	if !slices.Equal(got, []string{`HOME=C:\Users\amy`, `PATH=C:\Git\usr\bin`}) {
		t.Errorf("got %q", got)
	}
	env := []string{`PATH=C:\x`}
	if got := prependPath(env, nil); !slices.Equal(got, env) {
		t.Errorf("no directories changed the environment: %q", got)
	}
}
