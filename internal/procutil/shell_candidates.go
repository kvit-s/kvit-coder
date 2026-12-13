package procutil

import "strings"

// Windows shell discovery helpers, kept free of build tags and OS-specific
// calls so they are unit-testable on any platform. shell_windows.go feeds
// them the real environment; the installer script
// (scripts/portable-install.ps1) mirrors the same search order.
//
// Background: a default Git for Windows install puts only Git\cmd (git.exe)
// on PATH, not Git\usr\bin (sh.exe). So "git works, sh.exe not found" is the
// common case, not a broken install — and the fix is to derive sh.exe from
// git.exe's location rather than demand sh.exe itself be on PATH.

// gitShCandidates derives sh.exe locations from the path of a git.exe. It
// walks up to two levels above git.exe's directory trying the usr\bin, bin
// and same-dir layouts, which covers Git\cmd\git.exe, Git\bin\git.exe and
// Git\mingw64\bin\git.exe. A bare name with no directory yields nothing.
func gitShCandidates(gitExe string) []string {
	p := strings.ReplaceAll(gitExe, "/", "\\")
	dir, ok := splitDir(p)
	if !ok {
		return nil
	}
	var out []string
	add := func(d string) {
		out = append(out, d+"\\usr\\bin\\sh.exe", d+"\\bin\\sh.exe", d+"\\sh.exe")
	}
	add(dir)
	if parent, ok := splitDir(dir); ok {
		add(parent)
		if grand, ok := splitDir(parent); ok {
			add(grand)
		}
	}
	return out
}

func splitDir(p string) (string, bool) {
	i := strings.LastIndex(p, "\\")
	if i <= 0 {
		return "", false
	}
	return p[:i], true
}

// shellSearchBases returns the install-root bases to look under for a Git
// directory, in order: the ProgramFiles variants (ProgramW6432 matters to a
// 32-bit process, where ProgramFiles points at the x86 tree), then the
// per-user install root (no admin rights needed), then hardcoded defaults
// for when the environment itself is missing entries.
func shellSearchBases(getenv func(string) string) []string {
	var bases []string
	for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "ProgramW6432"} {
		if b := getenv(env); b != "" {
			bases = append(bases, b)
		}
	}
	if lad := getenv("LocalAppData"); lad != "" {
		bases = append(bases, lad+"\\Programs")
	} else if profile := getenv("USERPROFILE"); profile != "" {
		bases = append(bases, profile+"\\AppData\\Local\\Programs")
	}
	bases = append(bases, `C:\Program Files`, `C:\Program Files (x86)`)
	return bases
}

// shellToolDirs is the directories holding the programs a POSIX shell on
// Windows expects to find, for the sh.exe at shell, in the order Git Bash puts
// them on PATH: <root>\mingw64\bin, <root>\usr\bin, then sh.exe's own
// directory, where <root> is the install above usr\bin or bin. Only those
// isDir confirms are kept, each once. A bare name yields nothing.
//
// Git for Windows' sh.exe started directly, as kvit-coder starts it, does not
// run Git Bash's profile: it takes the Windows PATH as it is, and a default
// install has only Git\cmd there. Its ls, cat and head are in Git\usr\bin, so
// every command but the shell's built-ins fails with "command not found".
func shellToolDirs(shell string, isDir func(string) bool) []string {
	dir, ok := splitDir(strings.ReplaceAll(shell, "/", "\\"))
	if !ok {
		return nil
	}
	var candidates []string
	lower := strings.ToLower(dir)
	switch {
	case strings.HasSuffix(lower, `\usr\bin`):
		root := dir[:len(dir)-len(`\usr\bin`)]
		candidates = append(candidates, root+`\mingw64\bin`, dir)
	case strings.HasSuffix(lower, `\bin`):
		root := dir[:len(dir)-len(`\bin`)]
		candidates = append(candidates, root+`\mingw64\bin`, root+`\usr\bin`, dir)
	default:
		candidates = append(candidates, dir)
	}
	var out []string
	for _, c := range candidates {
		if !containsFold(out, c) && isDir(c) {
			out = append(out, c)
		}
	}
	return out
}

// prependPath returns env with dirs at the front of its PATH, each dropped
// from where it stood later in the list. Windows spells the variable Path as
// often as PATH and treats the two as one, so the name is matched without
// regard to case and kept as it was. With no PATH in env, one is added.
func prependPath(env []string, dirs []string) []string {
	if len(dirs) == 0 {
		return env
	}
	out := make([]string, 0, len(env)+1)
	found := false
	for _, kv := range env {
		eq := strings.Index(kv, "=")
		// Windows keeps per-drive directories as "=C:=C:\..."; a name never
		// starts at the '=' of one of those.
		if eq <= 0 || !strings.EqualFold(kv[:eq], "PATH") {
			out = append(out, kv)
			continue
		}
		found = true
		entries := append([]string(nil), dirs...)
		for _, e := range strings.Split(kv[eq+1:], ";") {
			if e == "" || containsFold(dirs, strings.TrimRight(e, `\`)) {
				continue
			}
			entries = append(entries, e)
		}
		out = append(out, kv[:eq+1]+strings.Join(entries, ";"))
	}
	if !found {
		out = append(out, "PATH="+strings.Join(dirs, ";"))
	}
	return out
}

func containsFold(list []string, s string) bool {
	for _, e := range list {
		if strings.EqualFold(e, s) {
			return true
		}
	}
	return false
}
