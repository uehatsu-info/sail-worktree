package main

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const sampleCompose = `services:
    laravel.test:
        ports:
            - '${APP_PORT:-80}:80'
            - '${VITE_PORT:-5173}:${VITE_PORT:-5173}'
    mysql:
        ports:
            - '${FORWARD_DB_PORT:-3306}:3306'
`

func TestDetectPortVars(t *testing.T) {
	v := detectPortVars(sampleCompose)
	want := []PortVar{{"APP_PORT", 80}, {"VITE_PORT", 5173}, {"FORWARD_DB_PORT", 3306}}
	if len(v) != len(want) {
		t.Fatalf("got %v", v)
	}
	for i := range want {
		if v[i] != want[i] {
			t.Errorf("%d: got %v want %v", i, v[i], want[i])
		}
	}
}

func TestAllocate(t *testing.T) {
	vars := []PortVar{{"APP_PORT", 80}, {"DB", 3306}}
	free := func(p int) bool { return p != 81 }
	got, err := allocatePorts(vars, map[string]int{"DB": 3310}, map[int]bool{82: true}, free)
	if err != nil {
		t.Fatal(err)
	}
	if got["DB"] != 3310 || got["APP_PORT"] != 83 {
		t.Errorf("got %v", got)
	}
	// An existing assignment taken by another worktree is reassigned
	got, _ = allocatePorts(vars, map[string]int{"DB": 3310}, map[int]bool{3310: true}, func(int) bool { return true })
	if got["DB"] != 3307 {
		t.Errorf("got %v", got)
	}
	// An assignment that is not a port number (a hand-edited registry) is replaced, not written to .env again.
	for _, bad := range []int{0, -1, 65536, 70000} {
		got, _ = allocatePorts(vars, map[string]int{"APP_PORT": bad}, nil, func(int) bool { return true })
		if got["APP_PORT"] != 81 {
			t.Errorf("current %d: got %v", bad, got)
		}
	}
}

func TestEnvSet(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".env")
	e := &envFile{lines: []string{"# c", "APP_PORT=80", "APP_URL=\"http://localhost\""}}
	e.Set("APP_PORT", "81")
	e.Set("NEW", "1")
	if v, _ := e.Get("APP_URL"); v != "http://localhost" {
		t.Errorf("APP_URL=%q", v)
	}
	if err := e.Write(p); err != nil {
		t.Fatal(err)
	}
	r, _ := readEnv(p)
	if v, _ := r.Get("APP_PORT"); v != "81" {
		t.Errorf("APP_PORT=%q", v)
	}
	if v, _ := r.Get("NEW"); v != "1" {
		t.Errorf("NEW=%q", v)
	}
}

func TestSessionCookieName(t *testing.T) {
	if got := sessionCookieName("app-wt-abc123"); got != "app-wt-abc123-session" {
		t.Errorf("got %q", got)
	}
}

func TestEnvSetCollapsesDuplicates(t *testing.T) {
	e := &envFile{lines: []string{"APP_PORT=80", "X=1", "export APP_PORT=90", "APP_PORT=95"}}
	e.Set("APP_PORT", "81")
	want := []string{"APP_PORT=81", "X=1"}
	if strings.Join(e.lines, "|") != strings.Join(want, "|") {
		t.Errorf("got %v want %v", e.lines, want)
	}
}

func TestEnvWriteMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no 0600 file permission")
	}
	dir := t.TempDir()
	p := filepath.Join(dir, ".env")
	e := &envFile{lines: []string{"A=1"}}
	if err := e.Write(p); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode of a new file = %v", fi.Mode().Perm())
	}
	// The mode of an existing file is unchanged
	if err := os.Chmod(p, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := e.Write(p); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o640 {
		t.Errorf("mode of an existing file changed to %v", fi.Mode().Perm())
	}
}

func TestCheckOwnEnv(t *testing.T) {
	dir := t.TempDir()
	if err := checkOwnEnv(filepath.Join(dir, ".env")); err != nil {
		t.Errorf("a missing file is allowed: %v", err)
	}
	real := filepath.Join(dir, "real")
	if err := os.WriteFile(real, []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkOwnEnv(real); err != nil {
		t.Errorf("a regular file is allowed: %v", err)
	}
}

// Kept apart from TestCheckOwnEnv so that its missing-file and regular-file checks are reported as run on Windows
// without the right to create links.
func TestCheckOwnEnvRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	if err := os.WriteFile(real, []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "sym")
	symlinkOrSkip(t, real, link)
	if err := checkOwnEnv(link); err == nil {
		t.Error("symbolic link not refused")
	}
	e := &envFile{lines: []string{"A=2"}}
	if err := e.Write(link); err == nil {
		t.Error("wrote through a symbolic link")
	}
	if b, _ := os.ReadFile(real); string(b) != "A=1\n" {
		t.Errorf("link target was rewritten: %q", b)
	}
}

func mustStat(t *testing.T, p string) os.FileInfo {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

func TestOverrideKey(t *testing.T) {
	if k, ok := (&envFile{lines: []string{"A=1", "# COMPOSE_FILE=x"}}).overrideKey(rmOverrideKeys); ok {
		t.Errorf("a comment is allowed: %s", k)
	}
	for _, k := range rmOverrideKeys {
		if got, ok := (&envFile{lines: []string{k + "=x"}}).overrideKey(rmOverrideKeys); !ok || got != k {
			t.Errorf("rm does not refuse %s", k)
		}
	}
	// COMPOSE_PROFILES is allowed by up and refused by rm.
	prof := &envFile{lines: []string{"COMPOSE_PROFILES=x"}}
	if _, ok := prof.overrideKey(upOverrideKeys); ok {
		t.Error("up refuses COMPOSE_PROFILES")
	}
	if _, ok := prof.overrideKey(rmOverrideKeys); !ok {
		t.Error("rm does not refuse COMPOSE_PROFILES")
	}
	for _, k := range []string{"COMPOSE_FILE", "COMPOSE_ENV_FILES", "SAIL_FILES"} {
		if _, ok := (&envFile{lines: []string{k + "=x"}}).overrideKey(upOverrideKeys); !ok {
			t.Errorf("up does not refuse %s", k)
		}
	}
}

func TestCleanEnv(t *testing.T) {
	t.Setenv("COMPOSE_FILE", "/evil.yaml")
	t.Setenv("COMPOSE_PROJECT_NAME", "other")
	t.Setenv("COMPOSE_PATH_SEPARATOR", ";")
	t.Setenv("SAIL_FILES", "x")
	t.Setenv("APP_PORT", "9999")
	t.Setenv("KEEP_ME", "1")
	got := strings.Join(cleanEnv([]string{"APP_PORT"}), "\n")
	for _, k := range []string{"COMPOSE_FILE=", "COMPOSE_PROJECT_NAME=", "COMPOSE_PATH_SEPARATOR=", "SAIL_FILES=", "APP_PORT="} {
		if strings.Contains(got, k) {
			t.Errorf("%s is left", k)
		}
	}
	if !strings.Contains(got, "KEEP_ME=1") {
		t.Error("an unrelated variable was removed")
	}
}

func TestFilterEnv(t *testing.T) {
	environ := []string{"compose_file=x", "Compose_Project_Name=y", "sail_files=z", "app_port=1", "KEEP=1", "=C:=C:\\", "PATH=/bin"}
	got := filterEnv(environ, []string{"app_port"})
	want := []string{"KEEP=1", "=C:=C:\\", "PATH=/bin"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %v want %v", got, want)
	}
	// Never nil even if everything is removed (a nil Env makes exec.Cmd inherit the parent environment).
	if got := filterEnv([]string{"COMPOSE_FILE=x"}, nil); got == nil || len(got) != 0 {
		t.Errorf("empty result is nil: %#v", got)
	}
	if got := filterEnv(nil, nil); got == nil {
		t.Error("nil when the input is empty")
	}
}

func TestLoopbackBindBlocked(t *testing.T) {
	perm := fmt.Errorf("listen: %w", os.ErrPermission)
	inUse := fmt.Errorf("listen: %w", syscall.EADDRINUSE)
	noAddr := fmt.Errorf("listen: %w", syscall.EADDRNOTAVAIL)
	cases := []struct {
		name string
		err  error
		goos string
		want bool
	}{
		{"a permission error on darwin (privileged port) is not taken", perm, "darwin", false},
		{"a permission error on linux is taken", perm, "linux", true},
		{"a permission error on windows is taken", perm, "windows", true},
		{"an environment without loopback is not taken", noAddr, "linux", false},
		{"in use is taken (darwin)", inUse, "darwin", true},
		{"in use is taken (linux)", inUse, "linux", true},
		{"any other error is taken", fmt.Errorf("boom"), "linux", true},
	}
	for _, c := range cases {
		if got := loopbackBindBlocked(c.err, c.goos); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}

func TestPortFreeDetectsLoopbackOnly(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	if portFree(port) {
		t.Errorf("port %d bound only on 127.0.0.1 was considered free", port)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// TestMain runs every test as if not on native Windows, so that the up and stop tests also run on the Windows CI;
// TestUpAndStopRefuseNativeWindows sets it back.
func TestMain(m *testing.M) {
	nativeWindows = false
	os.Exit(m.Run())
}

// Creates a main worktree and a linked worktree, and changes into the linked one.
// HOME and XDG_CONFIG_HOME point at temporary directories so that the real user's registry and settings are not touched.
func setupWorktreeRepo(t *testing.T) (main, wt string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	main = filepath.Join(base, "app")
	wt = filepath.Join(base, "app-feat")
	if err := os.Mkdir(main, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, main, "init", "-q", "-b", "main")
	cfg := `{"compose":"compose.yaml","port_vars":[{"name":"APP_PORT","default":80}]}`
	writeFile(t, filepath.Join(main, configName), cfg)
	runGit(t, main, "add", ".")
	runGit(t, main, "commit", "-q", "-m", "init")
	runGit(t, main, "worktree", "add", "-q", wt, "-b", "feat")
	t.Chdir(wt)
	return main, wt
}

func TestRmRefusesMismatchedProjectName(t *testing.T) {
	_, wt := setupWorktreeRepo(t)
	env := "COMPOSE_PROJECT_NAME=other-project\n"
	if err := os.WriteFile(filepath.Join(wt, ".env"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	err := cmdRm([]string{"-y"})
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Errorf("a name mismatch is not refused: %v", err)
	}
}

func TestNameMismatchErrorGuidance(t *testing.T) {
	msg := nameMismatchError("old-name", "app-feat-abc123").Error()
	if first, _, _ := strings.Cut(msg, "\n"); !strings.Contains(first, "set COMPOSE_PROJECT_NAME in .env to app-feat-abc123") {
		t.Errorf("the first line lacks the main remedy: %s", msg)
	}
	for _, want := range []string{`"old-name"`, "docker compose ls -a", "another worktree", "unset", "docker compose -p old-name down -v --rmi local --remove-orphans", "cannot be undone"} {
		if !strings.Contains(msg, want) {
			t.Errorf("%q is missing: %s", want, msg)
		}
	}
	// The steps are numbered and the irreversibility warning comes before the command to run.
	idx := func(s string) int { return strings.Index(msg, s) }
	if !(idx("\n  1. ") >= 0 && idx("\n  1. ") < idx("\n  2. ") && idx("\n  2. ") < idx("\n  3. ") && idx("cannot be undone") < idx("docker compose -p old-name")) {
		t.Errorf("the order of the steps is broken: %s", msg)
	}
}

// A long worktree name makes a long project name; it is still a name projectName made, so the recovery command is
// shown for it, up to the longest name projectName can make (#63); on native Windows it is never shown (#140). Only
// strings are used: such directories would not fit in a Windows path.
func TestNameMismatchErrorGuidesLongNames(t *testing.T) {
	for _, windows := range []bool{false, true} {
		nativeWindows = windows
		t.Cleanup(func() { nativeWindows = false })
		nameMismatchGuidesLongNames(t, windows)
	}
}

func nameMismatchGuidesLongNames(t *testing.T, windows bool) {
	got := projectName(filepath.Join("base", strings.Repeat("m", 255)), filepath.Join("base", strings.Repeat("w", 255)), "/p")
	if len(got) != 518 || !safeProjectName.MatchString(got) {
		t.Fatalf("projectName = %q (%d bytes), want a long name the hint accepts", got, len(got))
	}
	short := projectName(filepath.Join("base", "app"), filepath.Join("base", "app-"+strings.Repeat("feature-", 10)), "/p")
	for _, name := range []string{got, short, strings.Repeat("a", 600)} {
		msg := nameMismatchError(name, "app-feat-abc123").Error()
		// On native Windows the command is never shown: the name is most likely the one up wrote inside WSL2 (#140).
		if has := strings.Contains(msg, "docker compose -p "+name+" down"); has == windows {
			t.Errorf("windows=%v: recovery command shown=%v for %q (%d bytes): %s", windows, has, name, len(name), msg)
		}
	}
}

func TestNameMismatchErrorEscapesUntrustedNames(t *testing.T) {
	for _, windows := range []bool{false, true} {
		nativeWindows = windows
		t.Cleanup(func() { nativeWindows = false })
		nameMismatchEscapesUntrustedNames(t)
	}
}

func nameMismatchEscapesUntrustedNames(t *testing.T) {
	for _, bad := range []string{"x; rm -rf ~", "$(id)", "a`id`", "line1\nline2", "esc\x1b[31m", "-rf", "UPPER", "\u540d\u524d", "", strings.Repeat("a", 601)} {
		msg := nameMismatchError(bad, "app-feat-abc123").Error()
		if strings.Contains(msg, "docker compose -p") {
			t.Errorf("%q produced a command: %s", bad, msg)
		}
		for _, r := range msg {
			if r != '\n' && r < 0x20 || r == 0x7f {
				t.Errorf("%q: control character %U is not escaped: %q", bad, r, msg)
			}
		}
		if !strings.Contains(msg, fmt.Sprintf("%+q", bad)) {
			t.Errorf("%q is not shown with %%+q: %q", bad, msg)
		}
	}
	// An invalid want is shown quoted and escaped and is not mixed into the command.
	msg := nameMismatchError("old-name", "bad\nname $(id)").Error()
	if strings.Contains(msg, "bad\nname") || !strings.Contains(msg, `"bad\nname $(id)"`) {
		t.Errorf("want is not escaped properly: %q", msg)
	}
	if strings.Contains(msg, "-p bad") || strings.Contains(msg, "-p \"bad") {
		t.Errorf("want is mixed into the command: %q", msg)
	}
}

// On native Windows up is refused, so rm's refusals do not point to it, and the mismatch error offers neither "set the
// name and run rm again" nor the manual down -v command: the name is most likely the one up wrote inside WSL2, whose
// project runs on the same Docker daemon (#140). Elsewhere the message stays as the tests above pin it.
func TestNameMismatchErrorOnNativeWindows(t *testing.T) {
	windowsOnly := []string{"inside WSL2", "`sail-worktree rm --registry-only`", "`docker compose down -v`"}
	for _, windows := range []bool{false, true} {
		nativeWindows = windows
		t.Cleanup(func() { nativeWindows = false })
		msg := nameMismatchError("app-feat-wsl123", "app-feat-abc123").Error()
		for _, s := range windowsOnly {
			if strings.Contains(msg, s) != windows {
				t.Errorf("windows=%v: contains(%q) = %v: %s", windows, s, !windows, msg)
			}
		}
		for _, s := range []string{"set COMPOSE_PROJECT_NAME in .env to", "docker compose -p"} {
			if strings.Contains(msg, s) == windows {
				t.Errorf("windows=%v: contains(%q) = %v: %s", windows, s, windows, msg)
			}
		}
		if windows {
			if !strings.Contains(msg, "cannot be undone") {
				t.Errorf("the Windows message does not say that down -v cannot be undone: %s", msg)
			}
			for _, s := range []string{"run up", "where up has been run", "run `sail-worktree up`"} {
				if strings.Contains(msg, s) {
					t.Errorf("the Windows message points to up (%q): %s", s, msg)
				}
			}
			if first, _, _ := strings.Cut(msg, "\n"); !strings.Contains(first, `"app-feat-wsl123"`) || !strings.Contains(first, "app-feat-abc123") {
				t.Errorf("the first line does not name both names: %s", msg)
			}
		}
	}
}

// Through cmdRm on both systems: the mismatch and a missing .env are refused before the prompt, and on native Windows
// neither message points to up.
func TestRmRefusalsOnNativeWindows(t *testing.T) {
	_, wt := setupWorktreeRepo(t)
	for _, windows := range []bool{false, true} {
		nativeWindows = windows
		t.Cleanup(func() { nativeWindows = false })
		for _, env := range []string{"COMPOSE_PROJECT_NAME=app-feat-wsl123\n", ""} {
			envPath := filepath.Join(wt, ".env")
			if env == "" {
				if err := os.Remove(envPath); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(envPath, []byte(env), 0o600); err != nil {
				t.Fatal(err)
			}
			in := strings.NewReader("y\n")
			old := stdin
			stdin = in
			calls := captureRunner(t)
			err := cmdRm(nil)
			stdin = old
			if err == nil {
				t.Fatalf("windows=%v env=%q: not refused", windows, env)
			}
			if in.Len() != 2 || len(*calls) != 0 {
				t.Errorf("windows=%v env=%q: should refuse before the prompt but read stdin or ran a command", windows, env)
			}
			msg := err.Error()
			if points := strings.Contains(msg, "where up has been run") || strings.Contains(msg, "set COMPOSE_PROJECT_NAME in .env to"); points == windows {
				t.Errorf("windows=%v env=%q: old remedy shown=%v: %s", windows, env, points, msg)
			}
			for _, want := range []string{"inside WSL2", "`sail-worktree rm --registry-only`"} {
				if strings.Contains(msg, want) != windows {
					t.Errorf("windows=%v env=%q: contains(%q) = %v: %s", windows, env, want, !windows, msg)
				}
			}
		}
	}
}

func TestRmRefusalsDoNotReadStdin(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	proj := projectName(main, wt, wt)
	cases := map[string]struct{ env, want string }{
		"name mismatch":   {"COMPOSE_PROJECT_NAME=other\n", "does not match"},
		"refused key":     {"COMPOSE_PROJECT_NAME=" + proj + "\nCOMPOSE_PROFILES=x\n", "remove that line from .env before rm"},
		"missing compose": {"COMPOSE_PROJECT_NAME=" + proj + "\n", "compose file not found"},
	}
	for name, c := range cases {
		if err := os.WriteFile(filepath.Join(wt, ".env"), []byte(c.env), 0o600); err != nil {
			t.Fatal(err)
		}
		in := strings.NewReader("y\n")
		old := stdin
		stdin = in
		calls := captureRunner(t)
		err := cmdRm(nil)
		stdin = old
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: not refused as expected: %v", name, err)
		}
		if in.Len() != 2 || len(*calls) != 0 {
			t.Errorf("%s: should refuse before the prompt but read stdin or ran a command", name)
		}
	}
}

func TestRmRefusesBeforePromptWithoutReadingStdin(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	proj := projectName(main, wt, wt)
	// Only .env exists; there is no compose file (setupWorktreeRepo does not create one).
	if err := os.WriteFile(filepath.Join(wt, ".env"), []byte("COMPOSE_PROJECT_NAME="+proj+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	in := strings.NewReader("y\n")
	old := stdin
	stdin = in
	t.Cleanup(func() { stdin = old })
	calls := captureRunner(t)
	err := cmdRm(nil)
	if err == nil || !strings.Contains(err.Error(), "compose file not found") {
		t.Fatalf("a missing compose file is not refused: %v", err)
	}
	if in.Len() != 2 || len(*calls) != 0 {
		t.Errorf("should refuse before the prompt but read stdin or ran a command: remaining=%d calls=%d", in.Len(), len(*calls))
	}
}

func TestOverrideErrorsGuideBySource(t *testing.T) {
	cases := []struct {
		src  envSource
		want []string
	}{
		{envOwn, []string{".env has COMPOSE_FILE, so up cannot continue", "remove that line from .env"}},
		{envFromMain, []string{"the main worktree's .env has COMPOSE_FILE", "also affects the source of other worktrees", "create .env in this worktree first"}},
		{envFromMainExample, []string{"the main worktree's .env.example has COMPOSE_FILE", "Remove it from .env.example", "create .env in this worktree first"}},
	}
	for _, c := range cases {
		msg := upOverrideError("COMPOSE_FILE", c.src).Error()
		for _, w := range c.want {
			if !strings.Contains(msg, w) {
				t.Errorf("src=%d: %q is missing: %s", c.src, w, msg)
			}
		}
	}
}

func TestUpOverrideErrorSourceIsTracked(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeFakeSail(t, wt)
	captureRunner(t)
	// There is no .env and the main worktree's .env has COMPOSE_FILE.
	if err := os.WriteFile(filepath.Join(main, ".env"), []byte("COMPOSE_FILE=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmdUp(nil); err == nil || !strings.Contains(err.Error(), "the main worktree's .env has COMPOSE_FILE") {
		t.Errorf("the guidance does not come from the main .env: %v", err)
	}
	// There is no main .env and .env.example has COMPOSE_FILE.
	os.Remove(filepath.Join(main, ".env"))
	if err := os.WriteFile(filepath.Join(main, ".env.example"), []byte("COMPOSE_FILE=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmdUp(nil); err == nil || !strings.Contains(err.Error(), "the main worktree's .env.example has COMPOSE_FILE") {
		t.Errorf("the guidance does not come from .env.example: %v", err)
	}
	// The worktree's own .env has COMPOSE_FILE.
	if err := os.WriteFile(filepath.Join(wt, ".env"), []byte("COMPOSE_FILE=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmdUp(nil); err == nil || !strings.Contains(err.Error(), ".env has COMPOSE_FILE, so up cannot continue") {
		t.Errorf("the guidance is not for the worktree's own .env: %v", err)
	}
}

func TestRmAndUpRefuseComposeOverrides(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	proj := projectName(main, wt, wt)
	env := "COMPOSE_PROJECT_NAME=" + proj + "\nCOMPOSE_FILE=/evil.yaml\n"
	if err := os.WriteFile(filepath.Join(wt, ".env"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmdRm([]string{"-y"}); err == nil || !strings.Contains(err.Error(), "COMPOSE_FILE") {
		t.Errorf("rm does not refuse COMPOSE_FILE: %v", err)
	}
	if err := cmdUp(nil); err == nil || !strings.Contains(err.Error(), "COMPOSE_FILE") {
		t.Errorf("up does not refuse COMPOSE_FILE: %v", err)
	}
}

func TestUpRefusesSymlinkEnv(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	target := filepath.Join(main, ".env")
	if err := os.WriteFile(target, []byte("APP_URL=http://localhost\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, target, filepath.Join(wt, ".env"))
	if err := cmdUp(nil); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("up does not refuse a symbolic link: %v", err)
	}
	if b, _ := os.ReadFile(target); string(b) != "APP_URL=http://localhost\n" {
		t.Errorf("the main .env was rewritten: %q", b)
	}
}

func TestProjectNameIsStableAcrossSymlinkedPaths(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	link := filepath.Join(filepath.Dir(wt), "via-link")
	symlinkOrSkip(t, wt, link)
	root, _, err := worktreeRootAndPrefix(link)
	if err != nil {
		t.Fatal(err)
	}
	if root != wt {
		t.Errorf("not resolved to the real path: %q != %q", root, wt)
	}
	if projectName(main, root, root) != projectName(main, wt, wt) {
		t.Error("the project name depends on the path used")
	}
}

// oldProjectName is the formula of older versions for a project at the worktree root. It is valid only for a non-empty
// slug: an empty one gave "-<hash>".
func oldProjectName(main, root string) string {
	sum := sha1.Sum([]byte(root))
	slug := regexp.MustCompile(`[^a-z0-9_-]+`).ReplaceAllString(strings.ToLower(filepath.Base(main)+"-"+filepath.Base(root)), "-")
	return strings.Trim(slug, "-_") + "-" + hex.EncodeToString(sum[:])[:6]
}

// A project at the worktree root must keep the name older versions wrote to .env, or rm refuses existing worktrees.
func TestProjectNameOfRootProjectIsUnchanged(t *testing.T) {
	main := filepath.Join(t.TempDir(), "My App")
	wt := filepath.Join(t.TempDir(), "my-app_feat.x")
	if got, want := projectName(main, wt, wt), oldProjectName(main, wt); got != want {
		t.Errorf("projectName = %q, the old name was %q", got, want)
	}
}

// compose refuses a project name that does not match its rule, so sail up and rm would fail (#35).
func TestProjectNameIsValidForComposeWithoutASCIINames(t *testing.T) {
	compose := regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	for _, tc := range []struct{ main, wt string }{
		{"\u30a2\u30d7\u30ea", "\u30a2\u30d7\u30ea-\u65b0\u6a5f\u80fd"},
		{"\u00e9\u00e8", "\u00e0"},
		{"__", "-_."},
	} {
		mainTop := filepath.Join(t.TempDir(), tc.main)
		wtTop := filepath.Join(t.TempDir(), tc.wt)
		got := projectName(mainTop, wtTop, wtTop)
		sum := sha1.Sum([]byte(wtTop))
		if want := "wt-" + hex.EncodeToString(sum[:])[:6]; got != want {
			t.Errorf("%q, %q: projectName = %q, want %q", tc.main, tc.wt, got, want)
		}
		if !compose.MatchString(got) || !safeProjectName.MatchString(got) {
			t.Errorf("%q, %q: %q does not match the compose rule", tc.main, tc.wt, got)
		}
	}
	// A name with an ASCII letter or digit keeps the old formula, even next to non-ASCII characters.
	mainTop := filepath.Join(t.TempDir(), "\u30a2\u30d7\u30ea")
	wtTop := filepath.Join(t.TempDir(), "\u30a2-feat_")
	if got, want := projectName(mainTop, wtTop, wtTop), oldProjectName(mainTop, wtTop); got != want || !compose.MatchString(got) {
		t.Errorf("projectName = %q, the old name was %q", got, want)
	}
}

func TestProjectNameArguments(t *testing.T) {
	mainTop := filepath.Join(t.TempDir(), "app")
	wtTop := filepath.Join(t.TempDir(), "app-feat")
	root := filepath.Join(wtTop, "laravel")
	got := projectName(mainTop, wtTop, root)
	sum := sha1.Sum([]byte(root))
	if want := "app-app-feat-" + hex.EncodeToString(sum[:])[:6]; got != want {
		t.Errorf("projectName = %q, want %q (slug from the tops, hash of the project directory)", got, want)
	}
	if projectName(mainTop, root, wtTop) == got {
		t.Error("swapping wtTop and root does not change the name")
	}
}

func TestKeyOfHandlesExportWithTab(t *testing.T) {
	for _, l := range []string{"export COMPOSE_FILE=x", "export\tCOMPOSE_FILE=x", "  export   COMPOSE_FILE = x"} {
		if k, ok := keyOf(l); !ok || k != "COMPOSE_FILE" {
			t.Errorf("%q: key=%q ok=%v", l, k, ok)
		}
	}
	if k, _ := keyOf("exported=1"); k != "exported" {
		t.Errorf("a key that only starts with export: %q", k)
	}
}

func TestLoadConfigRejectsUnsafeCompose(t *testing.T) {
	bad := []string{"", "/etc/compose.yaml", `\etc\compose.yaml`, "../compose.yaml", "a/../../compose.yaml", "."}
	if runtime.GOOS == "windows" {
		// Drive and UNC paths are special only on Windows ("C:x" is an ordinary file name on unix).
		bad = append(bad, `C:\compose.yaml`, `C:compose.yaml`, `\\srv\share\compose.yaml`, `..\compose.yaml`)
	}
	for _, c := range bad {
		dir := t.TempDir()
		b := `{"compose":` + strconvQuote(c) + `,"port_vars":[]}`
		writeFile(t, filepath.Join(dir, configName), b)
		if _, err := loadConfig(dir); err == nil {
			t.Errorf("compose=%q is not refused", c)
		}
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, configName), `{"compose":"docker/compose.yaml","port_vars":[]}`)
	if _, err := loadConfig(dir); err != nil {
		t.Errorf("a relative path is allowed: %v", err)
	}
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

type call struct {
	dir  string
	env  []string
	name string
	args []string
}

// Replaces runner and records the calls (it uses a global variable, t.Setenv and t.Chdir, so tests cannot run in parallel).
func captureRunner(t *testing.T) *[]call {
	t.Helper()
	var calls []call
	old := runner
	runner = func(dir string, env []string, name string, args ...string) error {
		calls = append(calls, call{dir, env, name, args})
		return nil
	}
	t.Cleanup(func() { runner = old })
	return &calls
}

func TestRmPassesPinnedArguments(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	proj := projectName(main, wt, wt)
	if err := os.WriteFile(filepath.Join(wt, ".env"), []byte("COMPOSE_PROJECT_NAME="+proj+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(wt, "compose.yaml"), "services: {}\n")
	t.Setenv("COMPOSE_FILE", "/evil.yaml")
	calls := captureRunner(t)
	if err := cmdRm([]string{"-y"}); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 {
		t.Fatalf("number of calls = %d", len(*calls))
	}
	c := (*calls)[0]
	want := strings.Join(rmArgs(proj, wt, filepath.Join(wt, "compose.yaml")), " ")
	if c.name != "docker" || strings.Join(c.args, " ") != want {
		t.Errorf("arguments = %v", c.args)
	}
	for _, f := range []string{"--project-name " + proj, "--project-directory " + wt, "-f " + filepath.Join(wt, "compose.yaml")} {
		if !strings.Contains(want, f) {
			t.Errorf("%q is not pinned: %s", f, want)
		}
	}
	if strings.Contains(strings.Join(c.env, "\n"), "COMPOSE_FILE=") {
		t.Error("COMPOSE_FILE is left in the environment")
	}
}

// A shell variable named like a port variable of .sail-worktree.json would override .env when compose expands the
// compose file, so rm drops it as stop does; DOCKER_HOST is kept on purpose. (The detected configuration is covered by
// TestDetectedReservedNameRefusedOnlyByUpAndInit.)
func TestRmDropsShellPortVariables(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	if err := os.WriteFile(filepath.Join(wt, ".env"), []byte("COMPOSE_PROJECT_NAME="+projectName(main, wt, wt)+
		"\nAPP_PORT=81\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(wt, "compose.yaml"), "services: {}\n")
	// Windows compares names case-insensitively, so this one name stands for every case there.
	t.Setenv("app_port", "not-a-port")
	t.Setenv("DOCKER_HOST", "unix:///keep.sock")
	calls := captureRunner(t)
	if err := cmdRm([]string{"-y"}); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0].name != "docker" {
		t.Fatalf("calls = %+v", *calls)
	}
	for _, kv := range (*calls)[0].env {
		if k, _, _ := strings.Cut(kv, "="); strings.EqualFold(k, "APP_PORT") {
			t.Errorf("%s reaches docker", kv)
		}
	}
	if !slices.Contains((*calls)[0].env, "DOCKER_HOST=unix:///keep.sock") {
		t.Error("DOCKER_HOST was removed")
	}
}

func TestUpWritesEnvAndCleansSailEnvironment(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeFile(t, filepath.Join(main, ".env"), "APP_URL=http://localhost\nSESSION_COOKIE=old\nSESSION_COOKIE=older\n")
	if err := os.MkdirAll(filepath.Join(wt, "vendor", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "vendor", "bin", "sail"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APP_PORT", "9999")
	t.Setenv("COMPOSE_PROFILES", "x")
	calls := captureRunner(t)
	if err := cmdUp([]string{"-d"}); err != nil {
		t.Fatal(err)
	}
	e, err := readEnv(filepath.Join(wt, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	proj := projectName(main, wt, wt)
	if v, _ := e.Get("COMPOSE_PROJECT_NAME"); v != proj {
		t.Errorf("COMPOSE_PROJECT_NAME=%q", v)
	}
	if v, _ := e.Get("SESSION_COOKIE"); v != proj+"-session" {
		t.Errorf("SESSION_COOKIE=%q", v)
	}
	n := 0
	for _, l := range e.lines {
		if k, _ := keyOf(l); k == "SESSION_COOKIE" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("number of SESSION_COOKIE lines = %d", n)
	}
	if port, _ := e.Get("APP_PORT"); port == "" || port == "80" || port == "9999" {
		t.Errorf("APP_PORT=%q", port)
	}
	if u, _ := e.Get("APP_URL"); !strings.HasPrefix(u, "http://localhost:") {
		t.Errorf("APP_URL=%q", u)
	}
	if fi, _ := os.Stat(filepath.Join(wt, ".env")); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf(".env mode = %v", fi.Mode().Perm())
	}
	if len(*calls) != 1 || (*calls)[0].args[0] != "up" || (*calls)[0].args[1] != "-d" {
		t.Fatalf("calls to sail = %v", *calls)
	}
	env := strings.Join((*calls)[0].env, "\n")
	if strings.Contains(env, "APP_PORT=") || strings.Contains(env, "COMPOSE_PROFILES=") {
		t.Error("port variables or COMPOSE_* are left in sail's environment")
	}
}

func TestUpAndStopRefuseNativeWindows(t *testing.T) {
	_, wt := setupWorktreeRepo(t)
	writeFakeSail(t, wt)
	calls := captureRunner(t)
	nativeWindows = true
	t.Cleanup(func() { nativeWindows = false })
	commands := []struct {
		name string
		run  func([]string) error
	}{{"up", cmdUp}, {"stop", cmdStop}}
	refused := func(where string) {
		t.Helper()
		for _, c := range commands {
			err := c.run(nil)
			if err == nil || !strings.Contains(err.Error(), c.name+" does not run on native Windows") ||
				!strings.Contains(err.Error(), "inside WSL2") {
				t.Errorf("%s on native Windows (%s): %v", c.name, where, err)
			}
		}
	}
	refused("in a worktree")
	// Outside a repository the refusal still comes first: it is made before git is asked for the worktree.
	t.Chdir(t.TempDir())
	refused("outside a repository")
	t.Chdir(wt)
	if len(*calls) != 0 {
		t.Errorf("sail ran %d times", len(*calls))
	}
	if _, err := os.Lstat(filepath.Join(wt, ".env")); !os.IsNotExist(err) {
		t.Errorf(".env was written: %v", err)
	}
	reg, err := registryPath()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{reg, reg + ".lock"} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("%s was written: %v", p, err)
		}
	}
}

func writeFakeSail(t *testing.T, wt string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(wt, "vendor", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "vendor", "bin", "sail"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func captureStderr(t *testing.T) *strings.Builder {
	t.Helper()
	var b strings.Builder
	old := stderr
	stderr = &b
	t.Cleanup(func() { stderr = old })
	return &b
}

func TestStopDoesNotRefuseAndWarns(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeFakeSail(t, wt)
	// stop proceeds even with an override key or another project name (it warns instead of refusing).
	env := "COMPOSE_FILE=/other.yaml\nCOMPOSE_PROJECT_NAME=other-project\nCOMPOSE_PROFILES=x\n"
	if err := os.WriteFile(filepath.Join(wt, ".env"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	warn := captureStderr(t)
	calls := captureRunner(t)
	if err := cmdStop(nil); err != nil {
		t.Fatalf("stop refused: %v", err)
	}
	if len(*calls) != 1 || (*calls)[0].args[0] != "stop" {
		t.Fatalf("calls to sail = %v", *calls)
	}
	for _, want := range []string{"COMPOSE_FILE", `"other-project"`, strconvQuote(projectName(main, wt, wt))} {
		if !strings.Contains(warn.String(), want) {
			t.Errorf("the warning lacks %s: %s", want, warn)
		}
	}
	if strings.Contains(warn.String(), "COMPOSE_PROFILES") {
		t.Errorf("warned about COMPOSE_PROFILES: %s", warn)
	}
}

func TestStopAllowsSymlinkEnv(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeFakeSail(t, wt)
	target := filepath.Join(main, ".env")
	if err := os.WriteFile(target, []byte("COMPOSE_PROJECT_NAME=other-project\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, target, filepath.Join(wt, ".env"))
	warn := captureStderr(t)
	calls := captureRunner(t)
	if err := cmdStop(nil); err != nil || len(*calls) != 1 {
		t.Fatalf("stop: err=%v calls=%v", err, *calls)
	}
	// The link is not read, so its project name is not compared; the warning says that .env was not checked.
	if strings.Contains(warn.String(), "other-project") || !strings.Contains(warn.String(), ".env was not checked") ||
		!strings.Contains(warn.String(), "symbolic link") {
		t.Errorf("warning: %s", warn)
	}
}

// A .env larger than 1 MiB is not read (as status and the main record do), and stop says it could not check it.
func TestStopWarnsThatATooLargeEnvWasNotChecked(t *testing.T) {
	_, wt := setupWorktreeRepo(t)
	writeFakeSail(t, wt)
	writeFile(t, filepath.Join(wt, ".env"), "COMPOSE_FILE=other.yml\n"+envPadding(maxSmallFile))
	warn := captureStderr(t)
	calls := captureRunner(t)
	if err := cmdStop(nil); err != nil || len(*calls) != 1 {
		t.Fatalf("stop: err=%v calls=%v", err, *calls)
	}
	if strings.Contains(warn.String(), "has COMPOSE_FILE") || !strings.Contains(warn.String(), ".env was not checked") ||
		!strings.Contains(warn.String(), "larger than 1 MiB") {
		t.Errorf("warning: %s", warn)
	}
}

func TestStopDoesNotWarnWithoutProjectName(t *testing.T) {
	_, wt := setupWorktreeRepo(t)
	writeFakeSail(t, wt)
	warn := captureStderr(t)
	calls := captureRunner(t)
	if err := os.WriteFile(filepath.Join(wt, ".env"), []byte("APP_URL=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmdStop(nil); err != nil || len(*calls) != 1 || warn.Len() != 0 {
		t.Errorf("err=%v warn=%s", err, warn)
	}
}

func TestStopDoesNotWarnInMainWorktree(t *testing.T) {
	main, _ := setupWorktreeRepo(t)
	writeFakeSail(t, main)
	if err := os.WriteFile(filepath.Join(main, ".env"), []byte("COMPOSE_PROJECT_NAME=whatever\nCOMPOSE_FILE=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(main)
	warn := captureStderr(t)
	calls := captureRunner(t)
	if err := cmdStop(nil); err != nil || len(*calls) != 1 || warn.Len() != 0 {
		t.Errorf("err=%v calls=%v warn=%s", err, *calls, warn)
	}
}

func TestUpAllowsProfilesRefusesEnvFiles(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeFakeSail(t, wt)
	proj := projectName(main, wt, wt)
	write := func(extra string) {
		if err := os.WriteFile(filepath.Join(wt, ".env"), []byte("COMPOSE_PROJECT_NAME="+proj+"\n"+extra), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	calls := captureRunner(t)
	write("COMPOSE_PROFILES=debug\n")
	if err := cmdUp(nil); err != nil || len(*calls) != 1 {
		t.Fatalf("up refused COMPOSE_PROFILES: err=%v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(wt, ".env")); !strings.Contains(string(b), "COMPOSE_PROFILES=debug") {
		t.Errorf("COMPOSE_PROFILES disappeared: %s", b)
	}
	write("COMPOSE_ENV_FILES=other.env\n")
	if err := cmdUp(nil); err == nil || !strings.Contains(err.Error(), "COMPOSE_ENV_FILES") {
		t.Errorf("up does not refuse COMPOSE_ENV_FILES: %v", err)
	}
}

func TestRmRefusesProfiles(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	proj := projectName(main, wt, wt)
	if err := os.WriteFile(filepath.Join(wt, ".env"), []byte("COMPOSE_PROJECT_NAME="+proj+"\nCOMPOSE_PROFILES=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := captureRunner(t)
	if err := cmdRm([]string{"-y"}); err == nil || !strings.Contains(err.Error(), "COMPOSE_PROFILES") || len(*calls) != 0 {
		t.Errorf("rm does not refuse COMPOSE_PROFILES: %v", err)
	}
}

func TestReadEnvIfRegularSkipsNonRegular(t *testing.T) {
	dir := t.TempDir()
	// A missing file keeps the unwrapped error, which stop and readMainEnv tell apart from a refusal.
	if _, err := readEnvIfRegular(filepath.Join(dir, "missing")); !os.IsNotExist(err) {
		t.Errorf("missing file: err = %v", err)
	}
	real := filepath.Join(dir, "real")
	if err := os.WriteFile(real, []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if e, err := readEnvIfRegular(real); err != nil {
		t.Errorf("cannot read a regular file: %v", err)
	} else if v, _ := e.Get("A"); v != "1" {
		t.Errorf("A=%q", v)
	}
	// An extra check: the rest of the test needs no link, so do not skip the whole test on Windows.
	if trySymlink(t, real, filepath.Join(dir, "link")) {
		if _, err := readEnvIfRegular(filepath.Join(dir, "link")); !errors.Is(err, errEnvNotRegular) {
			t.Errorf("link: err = %v", err)
		}
	}
	if _, err := readEnvIfRegular(dir); !errors.Is(err, errEnvNotRegular) || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("directory: err = %v", err)
	}
}

// readEnv (the copy source) follows links but refuses what is not a regular file; this one also runs on Windows (#123).
func TestReadEnvRefusesNonRegular(t *testing.T) {
	if _, err := readEnv(t.TempDir()); err == nil || !strings.Contains(err.Error(), "is not a regular file") {
		t.Errorf("directory: err = %v", err)
	}
}

// envPadding is comment lines of 100 bytes each, at least n bytes in all: many lines, since parseEnv's scanner also
// limits a single line.
func envPadding(n int) string {
	line := "#" + strings.Repeat("x", 98) + "\n"
	return strings.Repeat(line, (n+len(line)-1)/len(line))
}

func TestReadEnvIfRegularRefusesALargerFile(t *testing.T) {
	dir := t.TempDir()
	pad := envPadding(maxSmallFile - 100)
	want := strings.Repeat("1", maxSmallFile-len(pad)-3)
	fit := pad + "A=" + want + "\n"
	if len(fit) != maxSmallFile {
		t.Fatalf("fixture is %d bytes", len(fit))
	}
	p := filepath.Join(dir, "env")
	writeFile(t, p, fit)
	for name, read := range map[string]func(string) (*envFile, error){"readEnvIfRegular": readEnvIfRegular, "readEnv": readEnv} {
		writeFile(t, p, fit)
		if e, err := read(p); err != nil {
			t.Errorf("%s cannot read a file of exactly maxSmallFile bytes: %v", name, err)
		} else if v, _ := e.Get("A"); v != want {
			t.Errorf("%s cut the last line: A=%q", name, v)
		}
		writeFile(t, p, fit+"B=2\n")
		if _, err := read(p); !errors.Is(err, errEnvTooLarge) || !strings.Contains(err.Error(), "larger than 1 MiB") {
			t.Errorf("%s read a file larger than maxSmallFile: err = %v", name, err)
		}
	}
}

// A cut main .env could drop a port variable near its end and record the default silently; the record is kept instead.
func TestUpKeepsTheMainRecordWhenTheMainEnvIsTooLarge(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeFakeSail(t, wt)
	writeFile(t, filepath.Join(wt, ".env"), "APP_NAME=x\n")
	writeFile(t, filepath.Join(main, ".env"), envPadding(maxSmallFile)+"APP_PORT=8124\n")
	reg := &Registry{Worktrees: map[string]map[string]int{}, Mains: map[string]MainRecord{
		main: {Ports: map[string]int{"APP_PORT": 8200}, Defaults: map[string]int{"APP_PORT": 80}},
	}}
	if err := reg.save(); err != nil {
		t.Fatal(err)
	}
	captureRunner(t)
	errOut := captureStderr(t)
	if err := cmdUp(nil); err != nil {
		t.Fatal(err)
	}
	reg, _ = loadRegistry()
	if got := reg.Mains[main].Ports["APP_PORT"]; got != 8200 {
		t.Errorf("the record was replaced from a cut .env: APP_PORT=%d", got)
	}
	if !strings.Contains(errOut.String(), mainEnvUnreadable(main)) || !strings.Contains(errOut.String(), "is larger than 1 MiB") {
		t.Errorf("no warning that names the cause: %q", errOut.String())
	}
}

func newLinkedDir(t *testing.T, names ...string) (real string, links []string) {
	t.Helper()
	base, err := realPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real = filepath.Join(base, "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		l := filepath.Join(base, n)
		symlinkOrSkip(t, real, l)
		links = append(links, l)
	}
	return real, links
}

func TestRegistryMigrate(t *testing.T) {
	real, links := newLinkedDir(t, "b-link", "a-link")
	gone := filepath.Join(filepath.Dir(real), "gone")

	// An alias key is merged into root and no alias remains. A key of a path that no longer exists is kept.
	r := &Registry{Worktrees: map[string]map[string]int{links[0]: {"APP_PORT": 81}, gone: {"APP_PORT": 82}}}
	r.migrate(real, "")
	if got := r.Worktrees[real]["APP_PORT"]; got != 81 {
		t.Errorf("not merged: %v", r.Worktrees)
	}
	if _, ok := r.Worktrees[links[0]]; ok {
		t.Errorf("an alias is left: %v", r.Worktrees)
	}
	if r.Worktrees[gone]["APP_PORT"] != 82 {
		t.Errorf("touched the key of a missing path: %v", r.Worktrees)
	}

	// An existing root entry wins and the alias is dropped (the alias's ports are not left in used).
	r = &Registry{Worktrees: map[string]map[string]int{real: {"APP_PORT": 90}, links[0]: {"APP_PORT": 81}}}
	r.migrate(real, "")
	if r.Worktrees[real]["APP_PORT"] != 90 || len(r.Worktrees) != 1 || r.used("other")[81] {
		t.Errorf("root does not win: %v", r.Worktrees)
	}

	// k == root is left unchanged.
	r = &Registry{Worktrees: map[string]map[string]int{real: {"APP_PORT": 90}}}
	r.migrate(real, "")
	if r.Worktrees[real]["APP_PORT"] != 90 || len(r.Worktrees) != 1 {
		t.Errorf("changed k==root: %v", r.Worktrees)
	}

	// With several aliases and no root entry, the smallest key (a-link) is adopted.
	r = &Registry{Worktrees: map[string]map[string]int{links[0]: {"APP_PORT": 81}, links[1]: {"APP_PORT": 82}}}
	r.migrate(real, "")
	if r.Worktrees[real]["APP_PORT"] != 82 || len(r.Worktrees) != 1 {
		t.Errorf("not adopted deterministically: %v", r.Worktrees)
	}
}

func TestUpReusesPortsRecordedUnderSymlinkedPath(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeFakeSail(t, wt)
	if err := os.WriteFile(filepath.Join(main, ".env"), []byte("APP_URL=http://localhost\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	symlinkOrSkip(t, wt, alias)
	reg, err := loadRegistry()
	if err != nil {
		t.Fatal(err)
	}
	reg.Worktrees[alias] = map[string]int{"APP_PORT": 8123}
	if err := reg.save(); err != nil {
		t.Fatal(err)
	}
	captureRunner(t)
	if err := cmdUp(nil); err != nil {
		t.Fatal(err)
	}
	e, _ := readEnv(filepath.Join(wt, ".env"))
	if v, _ := e.Get("APP_PORT"); v != "8123" {
		t.Errorf("the port recorded under the alias is not reused: APP_PORT=%q", v)
	}
	reg, _ = loadRegistry()
	if _, ok := reg.Worktrees[alias]; ok || reg.Worktrees[wt]["APP_PORT"] != 8123 {
		t.Errorf("registry not migrated: %v", reg.Worktrees)
	}
}

// up finds alias keys before the lock and resolves only those under it (#93): one recorded meanwhile is left for a
// later run.
func TestUpResolvesOnlyAliasesFoundBeforeTheLock(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeFakeSail(t, wt)
	writeFile(t, filepath.Join(main, ".env"), "APP_NAME=x\n")
	dir := t.TempDir()
	early, late := filepath.Join(dir, "early"), filepath.Join(dir, "late")
	symlinkOrSkip(t, wt, early)
	symlinkOrSkip(t, wt, late)
	saveRegistry(t, &Registry{Worktrees: map[string]map[string]int{early: {"APP_PORT": 8123}}})
	betweenUpReadAndLock(t, func() {
		saveRegistry(t, &Registry{Worktrees: map[string]map[string]int{early: {"APP_PORT": 8123}, late: {"APP_PORT": 8124}}})
	})
	captureRunner(t)
	captureStdout(t)
	if err := cmdUp(nil); err != nil {
		t.Fatal(err)
	}
	reg, _ := loadRegistry()
	if _, ok := reg.Worktrees[early]; ok || reg.Worktrees[wt]["APP_PORT"] != 8123 || reg.Worktrees[late]["APP_PORT"] != 8124 {
		t.Errorf("worktrees = %v, want early folded into the root and late left alone", reg.Worktrees)
	}
}

// The source of a new .env is read before the lock (#93): a change after the read is not copied.
func TestUpReadsTheCopySourceBeforeTheLock(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeFakeSail(t, wt)
	writeFile(t, filepath.Join(main, ".env"), "APP_NAME=before\n")
	betweenUpReadAndLock(t, func() { writeFile(t, filepath.Join(main, ".env"), "APP_NAME=after\n") })
	captureRunner(t)
	out := captureStdout(t)
	if err := cmdUp(nil); err != nil {
		t.Fatal(err)
	}
	e, _ := readEnv(filepath.Join(wt, ".env"))
	if v, _ := e.Get("APP_NAME"); v != "before" {
		t.Errorf("APP_NAME = %q, want the source as read before the lock", v)
	}
	if !strings.Contains(out.String(), "created .env (copied from the main worktree)") {
		t.Errorf("output:\n%s", out)
	}
}

// A source that cannot be read fails before the lock is taken.
func TestUpFailsOnTheCopySourceBeforeTheLock(t *testing.T) {
	_, wt := setupWorktreeRepo(t)
	writeFakeSail(t, wt)
	old := upLock
	upLock = func() (func(), error) {
		t.Error("the lock was taken")
		return lockRegistry()
	}
	t.Cleanup(func() { upLock = old })
	captureRunner(t)
	captureStdout(t)
	if err := cmdUp(nil); err == nil || !strings.Contains(err.Error(), "cannot copy .env from the main worktree's project directory") {
		t.Errorf("err = %v", err)
	}
}

// A .env that appeared while up waited for the lock (another up in this worktree) is used, not overwritten by the copy;
// one that is gone by then is copied after all.
func TestUpRereadsTheOwnEnvUnderTheLock(t *testing.T) {
	for _, tc := range []struct {
		name, before, want string // before: this worktree's .env before up; "" means none
		wait               func(wt string)
	}{
		{"appeared", "", "own", func(wt string) { writeFile(t, filepath.Join(wt, ".env"), "APP_NAME=own\n") }},
		{"gone", "APP_NAME=own\n", "main", func(wt string) {
			if err := os.Remove(filepath.Join(wt, ".env")); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			main, wt := setupWorktreeRepo(t)
			writeFakeSail(t, wt)
			writeFile(t, filepath.Join(main, ".env"), "APP_NAME=main\n")
			if tc.before != "" {
				writeFile(t, filepath.Join(wt, ".env"), tc.before)
			}
			betweenUpReadAndLock(t, func() { tc.wait(wt) })
			captureRunner(t)
			out := captureStdout(t)
			if err := cmdUp(nil); err != nil {
				t.Fatal(err)
			}
			e, _ := readEnv(filepath.Join(wt, ".env"))
			copied := strings.Contains(out.String(), "created .env")
			if v, _ := e.Get("APP_NAME"); v != tc.want || copied != (tc.want == "main") {
				t.Errorf("APP_NAME = %q, output:\n%s", v, out)
			}
		})
	}
}

// A refusal of the copy names the source read before the lock, not what is there by the time up locks.
func TestUpRefusalNamesTheSourceReadBeforeTheLock(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeFakeSail(t, wt)
	writeFile(t, filepath.Join(main, ".env"), "COMPOSE_FILE=x.yaml\n")
	betweenUpReadAndLock(t, func() {
		if err := os.Remove(filepath.Join(main, ".env")); err != nil {
			t.Fatal(err)
		}
	})
	captureRunner(t)
	captureStdout(t)
	if err := cmdUp(nil); err == nil || err.Error() != upOverrideError("COMPOSE_FILE", envFromMain).Error() {
		t.Errorf("err = %v", err)
	}
}

func TestRmReleasesAliasKeysAndFailsEarlyOnBrokenRegistry(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	proj := projectName(main, wt, wt)
	if err := os.WriteFile(filepath.Join(wt, ".env"), []byte("COMPOSE_PROJECT_NAME="+proj+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(wt, "compose.yaml"), "services: {}\n")
	// A broken registry fails without using docker or stdin.
	p, err := registryPath()
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, p, "{broken")
	in := strings.NewReader("y\n")
	old := stdin
	stdin = in
	t.Cleanup(func() { stdin = old })
	calls := captureRunner(t)
	if err := cmdRm(nil); err == nil || len(*calls) != 0 || in.Len() != 2 {
		t.Fatalf("a broken registry does not fail: err=%v calls=%d", err, len(*calls))
	}

	// Keys recorded under an alias are all released by rm.
	alias := filepath.Join(t.TempDir(), "alias")
	symlinkOrSkip(t, wt, alias)
	reg := &Registry{Worktrees: map[string]map[string]int{alias: {"APP_PORT": 8123}, "/other/wt": {"APP_PORT": 8200}}}
	if err := reg.save(); err != nil {
		t.Fatal(err)
	}
	if err := cmdRm([]string{"-y"}); err != nil || len(*calls) != 1 {
		t.Fatalf("rm: err=%v calls=%d", err, len(*calls))
	}
	reg, _ = loadRegistry()
	if len(reg.Worktrees) != 1 || reg.Worktrees["/other/wt"]["APP_PORT"] != 8200 {
		t.Errorf("the alias key was not released, or another worktree was removed: %v", reg.Worktrees)
	}
}

func writeRmFixtures(t *testing.T, main, wt string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(wt, ".env"), []byte("COMPOSE_PROJECT_NAME="+projectName(main, wt, wt)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(wt, "compose.yaml"), "services: {}\n")
}

func TestRmKeepsRegistryUpdatesMadeWhileDockerRuns(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeRmFixtures(t, main, wt)
	reg := &Registry{Worktrees: map[string]map[string]int{wt: {"APP_PORT": 8123}}}
	if err := reg.save(); err != nil {
		t.Fatal(err)
	}
	// The situation where another worktree's up updates the registry while docker is running.
	old := runner
	runner = func(string, []string, string, ...string) error {
		r, err := loadRegistry()
		if err != nil {
			return err
		}
		r.Worktrees["/during/rm"] = map[string]int{"APP_PORT": 8300}
		return r.save()
	}
	t.Cleanup(func() { runner = old })
	if err := cmdRm([]string{"-y"}); err != nil {
		t.Fatal(err)
	}
	reg, _ = loadRegistry()
	if _, ok := reg.Worktrees[wt]; ok || reg.Worktrees["/during/rm"]["APP_PORT"] != 8300 {
		t.Errorf("lost the update made while docker ran, or did not release: %v", reg.Worktrees)
	}
}

func TestRmDoesNotSaveRegistryWhenDockerFails(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeRmFixtures(t, main, wt)
	reg := &Registry{Worktrees: map[string]map[string]int{wt: {"APP_PORT": 8123}}}
	if err := reg.save(); err != nil {
		t.Fatal(err)
	}
	old := runner
	runner = func(string, []string, string, ...string) error { return fmt.Errorf("docker failed") }
	t.Cleanup(func() { runner = old })
	if err := cmdRm([]string{"-y"}); err == nil {
		t.Fatal("docker failure is not returned")
	}
	reg, _ = loadRegistry()
	if reg.Worktrees[wt]["APP_PORT"] != 8123 {
		t.Errorf("changed the registry when docker failed: %v", reg.Worktrees)
	}
}

// realTempDir returns a temporary directory whose path has no links in it (macOS TempDir is under /var -> /private/var).
func realTempDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// trySymlink creates a symbolic link and reports whether it exists. Only Windows may lack the right to create one;
// elsewhere a failure is a real error, because skipping would let the symlink-refusal tests pass without running.
func trySymlink(t *testing.T, oldname, newname string) bool {
	t.Helper()
	err := os.Symlink(oldname, newname)
	if err == nil {
		return true
	}
	if runtime.GOOS != "windows" {
		t.Fatalf("cannot create symbolic links (required off Windows, see AGENTS.md): %v", err)
	}
	// Shown with -v or on failure: tell why the symlink-refusal check was not verified.
	t.Logf("symbolic link check not verified: cannot create symbolic links here: %v", err)
	return false
}

// symlinkOrSkip is trySymlink for a test that cannot run without the link: it skips on Windows only and fails
// everywhere else.
func symlinkOrSkip(t *testing.T, oldname, newname string) {
	t.Helper()
	if !trySymlink(t, oldname, newname) {
		t.Skip("cannot create symbolic links here")
	}
}

// writeFile is for 0644 fixtures. Fixtures that must keep another mode (.env 0600, the sail script 0755 so that it is
// executable) call os.WriteFile themselves, so do not fold them into this helper.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// rmWorktree prepares a worktree that gets past every rm check but the compose one, with compose set to rel.
func rmWorktree(t *testing.T, rel string) (wt string) {
	t.Helper()
	main, wt := setupWorktreeRepo(t)
	writeFile(t, filepath.Join(wt, ".env"), "COMPOSE_PROJECT_NAME="+projectName(main, wt, wt)+"\n")
	cfg := fmt.Sprintf(`{"compose":%q,"port_vars":[{"name":"APP_PORT","default":80}]}`, rel)
	writeFile(t, filepath.Join(wt, configName), cfg)
	return wt
}

// expectRmRefusedBeforePrompt runs rm and checks the error, that stdin was not read and that no command ran.
func expectRmRefusedBeforePrompt(t *testing.T, want string) {
	t.Helper()
	in := strings.NewReader("y\n")
	old := stdin
	stdin = in
	t.Cleanup(func() { stdin = old })
	calls := captureRunner(t)
	err := cmdRm(nil)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want it to contain %q", err, want)
	}
	if in.Len() != 2 || len(*calls) != 0 {
		t.Errorf("should refuse before the prompt but read stdin or ran a command: remaining=%d calls=%d", in.Len(), len(*calls))
	}
}

// expectRmUsesComposeFile runs rm -y and checks the path given to -f.
func expectRmUsesComposeFile(t *testing.T, want string) {
	t.Helper()
	calls := captureRunner(t)
	if err := cmdRm([]string{"-y"}); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 {
		t.Fatalf("number of calls = %d", len(*calls))
	}
	args := (*calls)[0].args
	for i, a := range args {
		if a == "-f" && i+1 < len(args) {
			if args[i+1] != want {
				t.Errorf("-f = %q, want %q", args[i+1], want)
			}
			return
		}
	}
	t.Errorf("no -f in %v", args)
}

func TestRmRefusesComposeLinkedOutsideWorktree(t *testing.T) {
	wt := rmWorktree(t, "compose.yaml")
	outside := filepath.Join(realTempDir(t), "compose.yaml")
	writeFile(t, outside, "services: {}\n")
	symlinkOrSkip(t, outside, filepath.Join(wt, "compose.yaml"))
	expectRmRefusedBeforePrompt(t, "resolves outside the project directory")
}

func TestRmRefusesComposeBehindLinkedDirectory(t *testing.T) {
	wt := rmWorktree(t, "sub/compose.yaml")
	outsideDir := realTempDir(t)
	writeFile(t, filepath.Join(outsideDir, "compose.yaml"), "services: {}\n")
	symlinkOrSkip(t, outsideDir, filepath.Join(wt, "sub"))
	expectRmRefusedBeforePrompt(t, "resolves outside the project directory")
}

func TestRmRefusesComposeChainThatLeavesWorktree(t *testing.T) {
	wt := rmWorktree(t, "a.yaml")
	outside := filepath.Join(realTempDir(t), "compose.yaml")
	writeFile(t, outside, "services: {}\n")
	symlinkOrSkip(t, outside, filepath.Join(wt, "b.yaml"))
	symlinkOrSkip(t, filepath.Join(wt, "b.yaml"), filepath.Join(wt, "a.yaml"))
	expectRmRefusedBeforePrompt(t, "resolves outside the project directory")
}

func TestRmAcceptsComposeChainInsideWorktreeAndPassesRealPath(t *testing.T) {
	wt := rmWorktree(t, "a.yaml")
	real := filepath.Join(wt, "real", "compose.yaml")
	writeFile(t, real, "services: {}\n")
	symlinkOrSkip(t, real, filepath.Join(wt, "b.yaml"))
	symlinkOrSkip(t, filepath.Join(wt, "b.yaml"), filepath.Join(wt, "a.yaml"))
	// docker must get the checked real path, not the configured one (which would be resolved again).
	if real == filepath.Join(wt, "a.yaml") {
		t.Fatal("the test needs the real path to differ from the configured one")
	}
	expectRmUsesComposeFile(t, real)
}

func TestRmRefusesBrokenComposeLink(t *testing.T) {
	wt := rmWorktree(t, "compose.yaml")
	symlinkOrSkip(t, filepath.Join(wt, "missing.yaml"), filepath.Join(wt, "compose.yaml"))
	expectRmRefusedBeforePrompt(t, "compose file not found")
}

func TestRmRefusesComposeLinkedToDirectory(t *testing.T) {
	wt := rmWorktree(t, "compose.yaml")
	if err := os.Mkdir(filepath.Join(wt, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, filepath.Join(wt, "dir"), filepath.Join(wt, "compose.yaml"))
	expectRmRefusedBeforePrompt(t, "is not a regular file")
}

func TestRmThroughWorktreeAliasIsNotRefused(t *testing.T) {
	wt := rmWorktree(t, "compose.yaml")
	writeFile(t, filepath.Join(wt, "compose.yaml"), "services: {}\n")
	alias := filepath.Join(realTempDir(t), "alias")
	symlinkOrSkip(t, wt, alias)
	t.Chdir(alias)
	expectRmUsesComposeFile(t, filepath.Join(wt, "compose.yaml"))
}

func TestComposeInsideProject(t *testing.T) {
	root := realTempDir(t)
	writeFile(t, filepath.Join(root, "compose.yaml"), "services: {}\n")
	writeFile(t, filepath.Join(root, "..foo.yaml"), "services: {}\n")
	writeFile(t, filepath.Join(root, "..d", "compose.yaml"), "services: {}\n")
	writeFile(t, filepath.Join(filepath.Dir(root), "outside.yaml"), "services: {}\n")
	if err := os.Mkdir(filepath.Join(root, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	const notRegular = "is not a regular file"
	const notRegularHint = "use a regular file inside the project directory"
	cases := []struct {
		name, rel, want string // want is an error substring; empty means accepted
	}{
		{"regular file", "compose.yaml", ""},
		{"name that starts with two dots", "..foo.yaml", ""},
		{"directory that starts with two dots", filepath.Join("..d", "compose.yaml"), ""},
		{"missing file", "missing.yaml", "compose file not found"},
		{"directory", "dir", notRegular},
		{"the worktree itself", ".", notRegular},
		{"parent directory", "..", "resolves outside the project directory"},
		{"file in the parent directory", filepath.Join("..", "outside.yaml"), "resolves outside the project directory"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := composeInsideProject(root, c.rel)
			if c.want == "" {
				if err != nil || got != filepath.Join(root, c.rel) {
					t.Errorf("got %q, %v; want the file itself", got, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want it to contain %q", err, c.want)
			}
			if c.want == notRegular && !strings.Contains(err.Error(), notRegularHint) {
				t.Errorf("error = %v, want it to say how to recover: %q", err, notRegularHint)
			}
		})
	}
}

func TestEscapeControl(t *testing.T) {
	for in, want := range map[string]string{
		"plain text":             "plain text",
		"a\x1b[31mb":             `a\x1b[31mb`,
		"bell\a":                 `bell\a`,
		"tab\there":              `tab\there`,
		"del\x7f":                `del\x7f`,
		"c1\u0085":               `c1\u0085`,
		"bidi\u202egnp.exe":      `bidi\u202egnp.exe`,
		"isolate\u2066x":         `isolate\u2066x`,
		"csi\x9bb":               `csi\x9bb`,
		"line1\nline2":           "line1\nline2",
		"cr\rover":               `cr\rover`,
		"cut\xe6\x97":            `cut\xe6\x97`,
		"caf\u00e9 \u65e5\u672c": "caf\u00e9 \u65e5\u672c",
	} {
		if got := escapeControl(in); got != want {
			t.Errorf("escapeControl(%+q) = %+q, want %+q", in, got, want)
		}
	}
}

func TestPrintErrEscapes(t *testing.T) {
	var b strings.Builder
	printErr(&b, fmt.Errorf("open %s: denied", "/x/\x1b]0;title\a/.env"))
	if got, want := b.String(), "error: open /x/\\x1b]0;title\\a/.env: denied\n"; got != want {
		t.Errorf("printErr wrote %+q, want %+q", got, want)
	}
}

func TestWriteFileNoFollowRefusesLinksAndDirectories(t *testing.T) {
	dir := realTempDir(t)
	if err := os.Mkdir(filepath.Join(dir, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeFileNoFollow(filepath.Join(dir, "d"), []byte("x"), 0o600); err == nil {
		t.Error("wrote to a directory")
	}
	target := filepath.Join(dir, "target")
	writeFile(t, target, "keep\n")
	link := filepath.Join(dir, "link")
	symlinkOrSkip(t, target, link)
	if err := writeFileNoFollow(link, []byte("x"), 0o600); err == nil {
		t.Error("wrote through a symbolic link")
	}
	if b, _ := os.ReadFile(target); string(b) != "keep\n" {
		t.Errorf("link target was rewritten: %q", b)
	}
}

func TestWriteFileNoFollowCreatesAndReplaces(t *testing.T) {
	p := filepath.Join(realTempDir(t), "f")
	if err := writeFileNoFollow(p, []byte("long content\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeFileNoFollow(p, []byte("short\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "short\n" {
		t.Errorf("content = %q (not truncated)", b)
	}
}

func TestUpKeepsIPv6BracketsInAppURL(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeFile(t, filepath.Join(main, ".env"), "APP_URL=http://[::1]\n")
	writeFakeSail(t, wt)
	captureRunner(t)
	if err := cmdUp(nil); err != nil {
		t.Fatal(err)
	}
	e, err := readEnv(filepath.Join(wt, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	port, _ := e.Get("APP_PORT")
	if v, _ := e.Get("APP_URL"); v != "http://[::1]:"+port {
		t.Errorf("APP_URL=%q", v)
	}
}

func TestUpReplacesAnInvalidRecordedPort(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeFakeSail(t, wt)
	writeFile(t, filepath.Join(main, ".env"), "APP_NAME=x\n")
	reg := &Registry{Worktrees: map[string]map[string]int{wt: {"APP_PORT": 0}}}
	if err := reg.save(); err != nil {
		t.Fatal(err)
	}
	captureRunner(t)
	out := captureStdout(t)
	if err := cmdUp(nil); err != nil {
		t.Fatal(err)
	}
	e, _ := readEnv(filepath.Join(wt, ".env"))
	v, _ := e.Get("APP_PORT")
	if p, err := strconv.Atoi(v); err != nil || !validPort(p) {
		t.Fatalf("APP_PORT=%q", v)
	}
	if want := "  APP_PORT=" + v + " (was 0, which is not a valid port)\n"; !strings.Contains(out.String(), want) {
		t.Errorf("output does not contain %q:\n%s", want, out)
	}
}

// A branch whose configuration lacks a variable must not free the main worktree's port for it, and the port follows
// the main's .env (#88).
func TestUpKeepsAMainVariableUnknownToTheBranch(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeFakeSail(t, wt)
	writeFile(t, filepath.Join(main, ".env"), "APP_PORT=8080\nFORWARD_REDIS_PORT=6390\n")
	rec := MainRecord{Ports: map[string]int{"APP_PORT": 80, "FORWARD_REDIS_PORT": 6380},
		Defaults: map[string]int{"APP_PORT": 80, "FORWARD_REDIS_PORT": 6379}}
	if err := (&Registry{Worktrees: map[string]map[string]int{}, Mains: map[string]MainRecord{main: rec}}).save(); err != nil {
		t.Fatal(err)
	}
	captureRunner(t)
	captureStdout(t)
	if err := cmdUp(nil); err != nil {
		t.Fatal(err)
	}
	reg, _ := loadRegistry()
	got := reg.Mains[main]
	if got.Ports["APP_PORT"] != 8080 || got.Ports["FORWARD_REDIS_PORT"] != 6390 || got.Defaults["FORWARD_REDIS_PORT"] != 6379 {
		t.Errorf("main record = %+v", got)
	}
	if !reg.used("")[6390] {
		t.Error("the kept port is not avoided")
	}
}

// A record that another run changed while up waited for the lock keeps its kept variable as it is, but the value this
// up read is still avoided, as the configuration's own ports are.
func TestUpAvoidsTheKeptPortItReadWhenTheRecordChanged(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeFakeSail(t, wt)
	// The branch's configuration also has REDIS_PORT, so up allocates it; its default is 6389, so the first free
	// port it tries is 6390, the main's FORWARD_REDIS_PORT.
	cfg := `{"compose":"compose.yaml","port_vars":[{"name":"APP_PORT","default":80},{"name":"REDIS_PORT","default":6389}]}`
	writeFile(t, filepath.Join(wt, configName), cfg)
	writeFile(t, filepath.Join(main, ".env"), "APP_PORT=8080\nREDIS_PORT=6389\nFORWARD_REDIS_PORT=6390\n")
	rec := func(p int) MainRecord {
		return MainRecord{Ports: map[string]int{"APP_PORT": p, "REDIS_PORT": 6389, "FORWARD_REDIS_PORT": 6380},
			Defaults: map[string]int{"APP_PORT": 80, "REDIS_PORT": 6389, "FORWARD_REDIS_PORT": 6379}}
	}
	saveRegistry(t, &Registry{Mains: map[string]MainRecord{main: rec(80)}})
	betweenUpReadAndLock(t, func() { saveRegistry(t, &Registry{Mains: map[string]MainRecord{main: rec(81)}}) })
	captureRunner(t)
	captureStdout(t)
	if err := cmdUp(nil); err != nil {
		t.Fatal(err)
	}
	reg, _ := loadRegistry()
	if got := reg.Mains[main].Ports["FORWARD_REDIS_PORT"]; got != 6380 {
		t.Errorf("FORWARD_REDIS_PORT recorded = %d, want 6380 (the record changed meanwhile)", got)
	}
	if got := reg.Worktrees[wt]["REDIS_PORT"]; got == 6389 || got == 6390 || got == 6380 {
		t.Errorf("worktree REDIS_PORT = %d, want none of the main's ports", got)
	}
}

func TestUpRecordsMainPortsAndKeepsThemFree(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeFakeSail(t, wt)
	writeFile(t, filepath.Join(main, ".env"), "APP_PORT=8123\n")
	// This worktree holds the main's port already: up moves it.
	reg := &Registry{Worktrees: map[string]map[string]int{wt: {"APP_PORT": 8123}}}
	if err := reg.save(); err != nil {
		t.Fatal(err)
	}
	captureRunner(t)
	out := captureStdout(t)
	if err := cmdUp(nil); err != nil {
		t.Fatal(err)
	}
	e, _ := readEnv(filepath.Join(wt, ".env"))
	if v, _ := e.Get("APP_PORT"); v == "8123" || v == "" {
		t.Errorf("the worktree kept the main worktree's port: APP_PORT=%q", v)
	}
	if !strings.Contains(out.String(), "(was 8123,") {
		t.Errorf("the move is not reported:\n%s", out)
	}
	reg, _ = loadRegistry()
	rec, ok := reg.Mains[main]
	if !ok || rec.Ports["APP_PORT"] != 8123 || rec.Defaults["APP_PORT"] != 80 || len(rec.Worktrees) != 1 || rec.Worktrees[0] != wt {
		t.Errorf("main record = %+v (ok=%v)", rec, ok)
	}

	// Without the key in the main's .env, compose uses the default, and that is what is recorded.
	writeFile(t, filepath.Join(main, ".env"), "APP_NAME=x\n")
	if err := cmdUp(nil); err != nil {
		t.Fatal(err)
	}
	reg, _ = loadRegistry()
	if got := reg.Mains[main].Ports["APP_PORT"]; got != 80 {
		t.Errorf("APP_PORT recorded for the main = %d, want the default 80", got)
	}
}

// up reads the main's .env before the lock (#79): a change after the read is not seen by this run.
func TestUpReadsMainEnvBeforeTheLock(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeFakeSail(t, wt)
	writeFile(t, filepath.Join(main, ".env"), "APP_PORT=8123\n")
	betweenUpReadAndLock(t, func() { writeFile(t, filepath.Join(main, ".env"), "APP_PORT=8125\n") })
	captureRunner(t)
	captureStdout(t)
	if err := cmdUp(nil); err != nil {
		t.Fatal(err)
	}
	reg, _ := loadRegistry()
	if got := reg.Mains[main].Ports["APP_PORT"]; got != 8123 {
		t.Errorf("APP_PORT recorded for the main = %d, want 8123 (the read before the lock)", got)
	}
}

// A main record that another run changed while up waited for the lock is newer and stays, as in check (#79). When it
// comes from an older read (a check that waited too), the port this up read is still avoided.
func TestUpKeepsAMainRecordChangedBeforeTheLock(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeFakeSail(t, wt)
	writeFile(t, filepath.Join(main, ".env"), "APP_PORT=8124\n")
	// This worktree holds the port the main's .env now sets.
	saveRegistry(t, &Registry{Worktrees: map[string]map[string]int{wt: {"APP_PORT": 8124}}})
	betweenUpReadAndLock(t, func() {
		saveRegistry(t, &Registry{Worktrees: map[string]map[string]int{wt: {"APP_PORT": 8124}},
			Mains: map[string]MainRecord{main: mainRec(8123)}})
	})
	captureRunner(t)
	captureStdout(t)
	if err := cmdUp(nil); err != nil {
		t.Fatal(err)
	}
	reg, _ := loadRegistry()
	if rec := reg.Mains[main]; rec.Ports["APP_PORT"] != 8123 || len(rec.Worktrees) != 1 || rec.Worktrees[0] != wt {
		t.Errorf("main record = %+v, want APP_PORT 8123 (changed meanwhile) and the worktree listed", rec)
	}
	if got := reg.Worktrees[wt]["APP_PORT"]; got == 8123 || got == 8124 {
		t.Errorf("worktree APP_PORT = %d, want neither the recorded nor the read port of the main", got)
	}
}

func TestUpDoesNotReadSymlinkedMainEnvForTheRecord(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeFakeSail(t, wt)
	target := filepath.Join(t.TempDir(), "env")
	writeFile(t, target, "APP_PORT=8124\n")
	symlinkOrSkip(t, target, filepath.Join(main, ".env"))
	reg := &Registry{Worktrees: map[string]map[string]int{}, Mains: map[string]MainRecord{
		main: {Ports: map[string]int{"APP_PORT": 8200}, Defaults: map[string]int{"APP_PORT": 80}},
	}}
	if err := reg.save(); err != nil {
		t.Fatal(err)
	}
	captureRunner(t)
	errOut := captureStderr(t)
	if err := cmdUp(nil); err != nil {
		t.Fatal(err)
	}
	reg, _ = loadRegistry()
	if got := reg.Mains[main].Ports["APP_PORT"]; got != 8200 {
		t.Errorf("the record was replaced through a link: APP_PORT=%d", got)
	}
	if !strings.Contains(errOut.String(), mainEnvUnreadable(main)) {
		t.Errorf("no warning: %q", errOut.String())
	}
}

func TestUpDoesNotRecordMissingMainProjectDirectory(t *testing.T) {
	_, wt := setupSubdirWorktreeRepo(t, true)
	root := filepath.Join(wt, "laravel")
	writeFakeSail(t, root)
	writeFile(t, filepath.Join(root, ".env"), "APP_NAME=x\n")
	captureRunner(t)
	if err := cmdUp(nil); err != nil {
		t.Fatal(err)
	}
	reg, _ := loadRegistry()
	if len(reg.Mains) != 0 {
		t.Errorf("a missing main project directory was recorded: %+v", reg.Mains)
	}
}

func TestRmForgetsTheWorktreeButKeepsTheMain(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeRmFixtures(t, main, wt)
	reg := &Registry{Worktrees: map[string]map[string]int{wt: {"APP_PORT": 8123}}, Mains: map[string]MainRecord{
		main: {Ports: map[string]int{"APP_PORT": 80}, Defaults: map[string]int{"APP_PORT": 80}, Worktrees: []string{"/other", wt}},
	}}
	if err := reg.save(); err != nil {
		t.Fatal(err)
	}
	captureRunner(t)
	if err := cmdRm([]string{"-y"}); err != nil {
		t.Fatal(err)
	}
	reg, _ = loadRegistry()
	if rec := reg.Mains[main]; len(rec.Worktrees) != 1 || rec.Worktrees[0] != "/other" || rec.Ports["APP_PORT"] != 80 {
		t.Errorf("main record after rm = %+v", rec)
	}
}

func TestRmArgumentsAndConfirmation(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	proj := projectName(main, wt, wt)
	writeFile(t, filepath.Join(wt, ".env"), "COMPOSE_PROJECT_NAME="+proj+"\n")
	writeFile(t, filepath.Join(wt, "compose.yaml"), "services: {}\n")
	reg := &Registry{Worktrees: map[string]map[string]int{wt: {"APP_PORT": 8123}}}
	if err := reg.save(); err != nil {
		t.Fatal(err)
	}
	before := registryBytes(t)
	old := stdin
	t.Cleanup(func() { stdin = old })

	// An unknown argument is refused before anything is read or run.
	in := strings.NewReader("y\n")
	stdin = in
	calls := captureRunner(t)
	if err := cmdRm([]string{"--bogus"}); err == nil || !strings.Contains(err.Error(), "unknown argument: --bogus") ||
		in.Len() != 2 || len(*calls) != 0 {
		t.Fatalf("unknown argument: err=%v remaining=%d calls=%d", err, in.Len(), len(*calls))
	}

	// Anything but y or yes (an empty input included) aborts, and both lines go to the package stdout.
	for _, ans := range []string{"n\n", ""} {
		stdin = strings.NewReader(ans)
		out := captureStdout(t)
		if err := cmdRm(nil); err != nil || len(*calls) != 0 {
			t.Fatalf("%q: err=%v calls=%d", ans, err, len(*calls))
		}
		want := fmt.Sprintf("of project %q. Continue? [y/N] aborted\n", proj)
		if !strings.HasSuffix(out.String(), want) {
			t.Errorf("%q: output = %q, want a suffix %q", ans, out.String(), want)
		}
		if string(registryBytes(t)) != string(before) {
			t.Errorf("%q: the registry changed", ans)
		}
	}

	in = strings.NewReader(" YES \n")
	stdin = in
	out := captureStdout(t)
	if err := cmdRm(nil); err != nil || len(*calls) != 1 || in.Len() != 0 {
		t.Fatalf("yes: err=%v calls=%d remaining=%d", err, len(*calls), in.Len())
	}
	if s := out.String(); !strings.Contains(s, "[y/N] ") || strings.Contains(s, "aborted") ||
		!strings.HasSuffix(s, "released the port assignments\n") {
		t.Errorf("yes: output = %q", s)
	}
}

func TestHelpRequested(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		help    bool
		wantErr string
	}{
		{"up", []string{"--help"}, true, ""},
		{"up", []string{"-h", "-d"}, true, ""},
		{"up", []string{"-d", "--help"}, false, ""}, // for sail
		{"stop", []string{"-h"}, true, ""},
		{"stop", nil, false, ""},
		{"rm", []string{"-h"}, true, ""},
		{"rm", []string{"-y", "--help"}, false, "--help cannot be combined with other arguments"},
		{"ps", []string{"--json", "-h"}, false, "-h cannot be combined with other arguments"},
		{"ps", []string{"--json"}, false, ""},
		{"init", []string{"--help", "--bogus"}, false, "--help cannot be combined with other arguments"},
		{"prune", []string{"--help"}, true, ""},
	} {
		help, err := helpRequested(tc.name, tc.args)
		if help != tc.help || (err == nil) != (tc.wantErr == "") || err != nil && err.Error() != tc.wantErr {
			t.Errorf("%s %q: help = %v, err = %v; want %v, %q", tc.name, tc.args, help, err, tc.help, tc.wantErr)
		}
	}
}

// -h and --help print the usage before a command looks at anything: no prompt is read, nothing runs and the registry
// is not written (#63).
func TestEveryCommandAcceptsHelp(t *testing.T) {
	setupWorktreeRepo(t)
	captureStderr(t)
	calls := captureRunner(t)
	in := strings.NewReader("y\n")
	old := stdin
	stdin = in
	t.Cleanup(func() { stdin = old })
	for name := range commands {
		for _, h := range []string{"-h", "--help"} {
			out := captureStdout(t)
			if err := run(name, []string{h}); err != nil || !strings.Contains(out.String(), "Usage:") {
				t.Errorf("%s %s: err = %v, output = %q", name, h, err, out.String())
			}
		}
	}
	if in.Len() != 2 || len(*calls) != 0 {
		t.Errorf("help read stdin or ran a command: remaining=%d calls=%v", in.Len(), *calls)
	}
	if _, err := os.Stat(mustRegistryPath(t)); !os.IsNotExist(err) {
		t.Errorf("help wrote the registry: %v", err)
	}
	if err := run("rm", []string{"-y", "--help"}); err == nil || len(*calls) != 0 {
		t.Errorf("rm -y --help: err = %v, calls = %v", err, *calls)
	}
}

// setupBareWorktreeRepo creates a bare repository (app.git) with two linked worktrees, app-main on main and app-feat
// on feat, and chdirs into app-feat. There is no main worktree checkout (#69).
func setupBareWorktreeRepo(t *testing.T) (bare, mainWt, wt string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
	base := realTempDir(t)
	src := filepath.Join(base, "src")
	if err := os.Mkdir(src, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, src, "init", "-q", "-b", "main")
	writeFile(t, filepath.Join(src, configName), `{"compose":"compose.yaml","port_vars":[{"name":"APP_PORT","default":80}]}`)
	runGit(t, src, "add", ".")
	runGit(t, src, "commit", "-q", "-m", "init")
	bare = filepath.Join(base, "app.git")
	runGit(t, base, "clone", "-q", "--bare", src, bare)
	mainWt = filepath.Join(base, "app-main")
	wt = filepath.Join(base, "app-feat")
	runGit(t, bare, "worktree", "add", "-q", mainWt, "main")
	runGit(t, bare, "worktree", "add", "-q", "-b", "feat", wt)
	t.Chdir(wt)
	return bare, mainWt, wt
}

func TestParseMainWorktree(t *testing.T) {
	base := filepath.ToSlash(realTempDir(t))
	app, appGit, feat := base+"/app", base+"/app.git", base+"/app-feat"
	bareOut := "worktree " + appGit + "\nbare\n\nworktree " + feat + "\nHEAD abc\nbranch refs/heads/feat\n"
	if p, bare, err := parseMainWorktree(bareOut, false, false); err != nil || p != appGit || !bare {
		t.Errorf("bare listing: %q %v %v", p, bare, err)
	}
	normal := "worktree " + app + "\nHEAD abc\nbranch refs/heads/main\n\nworktree " + feat + "\nbare\n"
	if p, bare, err := parseMainWorktree(normal, false, false); err != nil || p != app || bare {
		t.Errorf("a bare line of a later record counts: %q %v %v", p, bare, err)
	}
	crlf := strings.ReplaceAll(bareOut, "\n", "\r\n")
	if p, bare, err := parseMainWorktree(crlf, false, true); err != nil || p != appGit || !bare {
		t.Errorf("CRLF listing on Windows: %q %v %v", p, bare, err)
	}
	if p, bare, err := parseMainWorktree(strings.ReplaceAll(bareOut, "\n", "\x00"), true, false); err != nil || p != appGit || !bare {
		t.Errorf("-z listing: %q %v %v", p, bare, err)
	}
	for _, bad := range []string{"", "worktree \nbare\n\nworktree " + feat + "\n", "worktree r/app\n", "worktree \"r/app\n"} {
		if _, _, err := parseMainWorktree(bad, false, false); err == nil {
			t.Errorf("accepted %q", bad)
		}
		if _, _, err := parseMainWorktree(strings.ReplaceAll(bad, "\n", "\x00"), true, false); err == nil {
			t.Errorf("accepted %q with -z", bad)
		}
	}
	// A bare line of the next record does not count for the main one, even without a blank line between them.
	if _, bare, err := parseMainWorktree("worktree "+app+"\nworktree "+appGit+"\nbare\n", false, false); err != nil || bare {
		t.Errorf("a later record's bare line counts: %v %v", bare, err)
	}
	// An absolute path whose name starts with a quote is returned as git printed it, and with -z a name with a newline
	// is read whole.
	if p, _, err := parseMainWorktree("worktree "+base+"/\"app\n", false, false); err != nil || p != base+`/"app` {
		t.Errorf("leading quote: %q %v", p, err)
	}
	if p, _, err := parseMainWorktree("worktree "+base+"/a\nb\x00bare\x00\x00", true, false); err != nil || p != base+"/a\nb" {
		t.Errorf("newline with -z: %q %v", p, err)
	}
}

func TestParseWorktreeRecords(t *testing.T) {
	out := "bare\nworktree /r/app\nHEAD 1\nbranch refs/heads/main\nworktree /r/a\nprunable gone\n\ndetached\n\nworktree \"q\nbare\n"
	// A bare line before the first record and a key after a blank line belong to no record; a worktree line starts a
	// record without a blank line before it; the path is kept as git printed it.
	got := parseWorktreeRecords(out, false, false)
	want := []worktreeInfo{{Path: "/r/app", Branch: "main"}, {Path: "/r/a", Prunable: true}, {Path: `"q`, Bare: true}}
	if !slices.Equal(got, want) {
		t.Errorf("records = %+v, want %+v", got, want)
	}
	// The same rules hold for NUL-separated fields.
	if got := parseWorktreeRecords(strings.ReplaceAll(out, "\n", "\x00"), true, false); !slices.Equal(got, want) {
		t.Errorf("-z records = %+v, want %+v", got, want)
	}
	crlf := "worktree /r/app\r\nbare\r\n\r\nworktree /r/b\r\n"
	if got := parseWorktreeRecords(crlf, false, true); len(got) != 2 || got[0].Path != "/r/app" || !got[0].Bare || got[1].Path != "/r/b" {
		t.Errorf("CRLF on Windows = %+v", got)
	}
	// Elsewhere \r may be part of a name, so it stays (and "\r" alone is no blank line).
	if got := parseWorktreeRecords(crlf, false, false); len(got) != 2 || got[0].Path != "/r/app\r" || got[0].Bare {
		t.Errorf("CRLF elsewhere = %+v", got)
	}
}

// A name with a newline that looks like the start of another record is one path with -z, and a forged record in the
// line format; a reason with a newline stays one field.
func TestParseWorktreeRecordsZKeepsNewlines(t *testing.T) {
	forged := "/r/x\nworktree /r/forged\nbare"
	z := "worktree /r/app\x00HEAD 1\x00branch refs/heads/main\x00\x00" +
		"worktree " + forged + "\x00HEAD 2\x00locked why\nworktree /r/l\x00prunable gone\nworktree /r/p\x00\x00" +
		"worktree \"q\x00detached\x00\x00"
	got := parseWorktreeRecords(z, true, false)
	want := []worktreeInfo{{Path: "/r/app", Branch: "main"}, {Path: forged, Prunable: true}, {Path: `"q`, Detached: true}}
	if !slices.Equal(got, want) {
		t.Errorf("-z records = %+v, want %+v", got, want)
	}
	lines := "worktree /r/app\n\nworktree " + forged + "\n"
	if got := parseWorktreeRecords(lines, false, false); len(got) != 3 || got[2].Path != "/r/forged" || !got[2].Bare {
		t.Errorf("line records = %+v (the documented limit of the line format)", got)
	}
}

func TestRunWorktreeListFallsBackOnlyWhenGitRefusesZ(t *testing.T) {
	repo := realTempDir(t)
	runGit(t, repo, "init", "-q")
	// A real usage error (exit 129) for the first call, as an older git gives for -z; it needs a repository, since
	// outside one git exits with 128 first.
	var calls [][]string
	out, z, err := runWorktreeList(func(args ...string) ([]byte, error) {
		calls = append(calls, args)
		if len(calls) == 1 {
			_, err := gitRaw(repo, "worktree", "list", "--porcelain", "--no-such-switch")
			return nil, err
		}
		return []byte("worktree /r/app\n"), nil
	}, true)
	if err != nil || z || out != "worktree /r/app\n" || len(calls) != 2 || slices.Contains(calls[1], "-z") || !slices.Contains(calls[0], "-z") {
		t.Errorf("fallback: %q %v %v, calls %q", out, z, err, calls)
	}
	// Without allowLines (another repository's listing) the refusal ends the listing: one run, errNoZ.
	calls = nil
	if out, _, err := runWorktreeList(func(args ...string) ([]byte, error) {
		calls = append(calls, args)
		_, err := gitRaw(repo, "worktree", "list", "--porcelain", "--no-such-switch")
		return []byte("worktree /r/app\n"), err
	}, false); !errors.Is(err, errNoZ) || out != "" || len(calls) != 1 {
		t.Errorf("no fallback: %q %v, calls %q", out, err, calls)
	}
	// Any other failure is not retried: a timeout or a broken repository could cost a second run.
	_, notRepo := gitRaw(repo, "-C", filepath.Join(repo, "missing"), "worktree", "list") // exit status 128
	for _, fail := range []error{errors.New("killed"), fmt.Errorf("git: %w", exec.ErrNotFound), notRepo} {
		calls = nil
		if _, _, err := runWorktreeList(func(args ...string) ([]byte, error) {
			calls = append(calls, args)
			return nil, fail
		}, true); err == nil || len(calls) != 1 {
			t.Errorf("%v: err %v, calls %q", fail, err, calls)
		}
	}
	calls = nil
	if out, z, err := runWorktreeList(func(args ...string) ([]byte, error) {
		calls = append(calls, args)
		return []byte("worktree /r/app\x00\x00"), nil
	}, false); err != nil || !z || out != "worktree /r/app\x00\x00" || len(calls) != 1 {
		t.Errorf("-z: %q %v %v, calls %q", out, z, err, calls)
	}
}

// git itself, through mainWorktree and listWorktrees: the names with a newline and a leading quote that the line format
// misreads or ps skipped. Neither character is allowed in a Windows file name; the parser tests cover them there.
func TestWorktreeListReadsNewlineAndQuoteNames(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a Windows file name cannot contain a newline or a double quote")
	}
	main, _ := setupWorktreeRepo(t)
	if _, err := gitRaw(main, "worktree", "list", "--porcelain", "-z"); usageRefused(err) {
		t.Skip("git before 2.36 has no -z, and the line format misreads these names by design")
	}
	base := filepath.Dir(main)
	forged := filepath.Join(base, "forged")
	nl := filepath.Join(base, "x\nworktree "+forged)
	quote := filepath.Join(base, `"q`)
	runGit(t, main, "worktree", "add", "-q", "-b", "nl", nl)
	runGit(t, main, "worktree", "add", "-q", "-b", "quote", quote)
	if p, _, err := mainWorktree(quote); err != nil || p != main {
		t.Errorf("mainWorktree = %q %v", p, err)
	}
	l, _, err := listWorktrees(nl, anyPath, false)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, w := range l {
		paths = append(paths, w.Path)
	}
	if !slices.Contains(paths, nl) || !slices.Contains(paths, quote) || slices.Contains(paths, forged) || paths[0] != main {
		t.Errorf("listed %q", paths)
	}
}

func TestUpInABareLayoutCopiesOwnEnvExampleAndRecordsNoMain(t *testing.T) {
	bare, mainWt, wt := setupBareWorktreeRepo(t)
	writeFile(t, filepath.Join(mainWt, ".env"), "FROM=main\n")
	writeFile(t, filepath.Join(wt, ".env.example"), "FROM=example\nAPP_URL=http://localhost\n")
	writeFakeSail(t, wt)
	captureRunner(t)
	out := captureStdout(t)
	if err := cmdUp(nil); err != nil {
		t.Fatal(err)
	}
	e, err := readEnv(filepath.Join(wt, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := e.Get("FROM"); v != "example" {
		t.Errorf("FROM=%q, want the worktree's own .env.example", v)
	}
	if v, _ := e.Get("COMPOSE_PROJECT_NAME"); v != projectName(bare, wt, wt) {
		t.Errorf("COMPOSE_PROJECT_NAME=%q, want %q", v, projectName(bare, wt, wt))
	}
	if !strings.Contains(out.String(), "copied from .env.example") {
		t.Errorf("output:\n%s", out)
	}
	reg, _ := loadRegistry()
	if len(reg.Mains) != 0 {
		t.Errorf("a main was recorded in a bare layout: %v", reg.Mains)
	}
	if reg.Worktrees[wt]["APP_PORT"] == 0 {
		t.Errorf("no ports recorded: %v", reg.Worktrees)
	}
}

func TestUpInABareLayoutWithoutEnvExampleFails(t *testing.T) {
	_, _, wt := setupBareWorktreeRepo(t)
	writeFakeSail(t, wt)
	calls := captureRunner(t)
	err := cmdUp(nil)
	if err == nil || !strings.Contains(err.Error(), "the repository is bare") || !strings.Contains(err.Error(), "create .env first") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(wt, ".env")); !os.IsNotExist(err) {
		t.Error(".env was written")
	}
	if len(*calls) != 0 {
		t.Errorf("sail ran: %v", *calls)
	}
}

func TestUpInABareLayoutRefusesALinkedEnvExample(t *testing.T) {
	_, _, wt := setupBareWorktreeRepo(t)
	target := filepath.Join(t.TempDir(), "secret")
	writeFile(t, target, "SECRET=1\n")
	symlinkOrSkip(t, target, filepath.Join(wt, ".env.example"))
	writeFakeSail(t, wt)
	captureRunner(t)
	err := cmdUp(nil)
	if err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(wt, ".env")); !os.IsNotExist(err) {
		t.Error(".env was written")
	}
}

func TestRmInABareLayout(t *testing.T) {
	bare, _, wt := setupBareWorktreeRepo(t)
	writeRmFixtures(t, bare, wt)
	saveRegistry(t, &Registry{Worktrees: map[string]map[string]int{wt: {"APP_PORT": 81}}})
	calls := captureRunner(t)
	if err := cmdRm([]string{"-y"}); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0].name != "docker" {
		t.Fatalf("calls = %v", *calls)
	}
	reg, _ := loadRegistry()
	if _, ok := reg.Worktrees[wt]; ok || len(reg.Mains) != 0 {
		t.Errorf("registry = %+v", reg)
	}
}

func TestUpInABareLayoutRefusesOverridesInEnvExample(t *testing.T) {
	_, _, wt := setupBareWorktreeRepo(t)
	writeFile(t, filepath.Join(wt, ".env.example"), "COMPOSE_FILE=other.yaml\n")
	writeFakeSail(t, wt)
	calls := captureRunner(t)
	err := cmdUp(nil)
	if err == nil || !strings.HasPrefix(err.Error(), ".env.example has COMPOSE_FILE") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(wt, ".env")); !os.IsNotExist(err) || len(*calls) != 0 {
		t.Errorf(".env was written or sail ran: %v", *calls)
	}
}

// The worktree on the main branch is a linked worktree like any other in a bare layout.
func TestUpInABareLayoutRunsInTheMainBranchWorktree(t *testing.T) {
	_, mainWt, _ := setupBareWorktreeRepo(t)
	t.Chdir(mainWt)
	writeFile(t, filepath.Join(mainWt, ".env"), "APP_PORT=80\n")
	writeFakeSail(t, mainWt)
	captureRunner(t)
	if err := cmdUp(nil); err != nil {
		t.Fatal(err)
	}
	if e, _ := readEnv(filepath.Join(mainWt, ".env")); e == nil {
		t.Fatal("no .env")
	} else if v, _ := e.Get("APP_PORT"); v == "" || v == "80" {
		t.Errorf("APP_PORT=%q, want a port above the default", v)
	}
}

// Every .env read refuses a file larger than 1 MiB and says so: up's own .env, the copy source and the bare layout's
// .env.example (#108).
func TestUpRefusesAnEnvLargerThan1MiB(t *testing.T) {
	large := "APP_NAME=x\n" + envPadding(maxSmallFile)
	t.Run("own", func(t *testing.T) {
		_, wt := setupWorktreeRepo(t)
		writeFakeSail(t, wt)
		writeFile(t, filepath.Join(wt, ".env"), large)
		calls := captureRunner(t)
		captureStdout(t)
		err := cmdUp(nil)
		if err == nil || !strings.Contains(err.Error(), "larger than 1 MiB") {
			t.Fatalf("err = %v", err)
		}
		if b, _ := os.ReadFile(filepath.Join(wt, ".env")); string(b) != large {
			t.Error(".env was rewritten")
		}
		if len(*calls) != 0 {
			t.Errorf("sail ran: %v", *calls)
		}
	})
	t.Run("copy source", func(t *testing.T) {
		main, wt := setupWorktreeRepo(t)
		writeFakeSail(t, wt)
		writeFile(t, filepath.Join(main, ".env"), large)
		captureRunner(t)
		captureStdout(t)
		captureStderr(t)
		err := cmdUp(nil)
		if err == nil || !strings.Contains(err.Error(), "cannot copy .env from the main worktree's project directory") || !strings.Contains(err.Error(), "larger than 1 MiB") {
			t.Fatalf("err = %v", err)
		}
		if _, err := os.Lstat(filepath.Join(wt, ".env")); !os.IsNotExist(err) {
			t.Error(".env was written")
		}
	})
	t.Run("bare env.example", func(t *testing.T) {
		_, _, wt := setupBareWorktreeRepo(t)
		writeFakeSail(t, wt)
		writeFile(t, filepath.Join(wt, ".env.example"), large)
		captureRunner(t)
		captureStdout(t)
		err := cmdUp(nil)
		if err == nil || !strings.Contains(err.Error(), "cannot copy .env") || !strings.Contains(err.Error(), "larger than 1 MiB") {
			t.Fatalf("err = %v", err)
		}
		if _, err := os.Lstat(filepath.Join(wt, ".env")); !os.IsNotExist(err) {
			t.Error(".env was written")
		}
	})
}

func TestRmRefusesAnEnvLargerThan1MiB(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeRmFixtures(t, main, wt)
	envPath := filepath.Join(wt, ".env")
	b, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, envPath, string(b)+envPadding(maxSmallFile))
	calls := captureRunner(t)
	in := strings.NewReader("y\n")
	old := stdin
	stdin = in
	t.Cleanup(func() { stdin = old })
	captureStdout(t)
	err = cmdRm(nil)
	if err == nil || !strings.Contains(err.Error(), "larger than 1 MiB") || strings.Contains(err.Error(), "where up has been run") {
		t.Fatalf("err = %v", err)
	}
	if in.Len() == 0 || len(*calls) != 0 {
		t.Errorf("rm went on: stdin read=%v calls=%v", in.Len() == 0, *calls)
	}
}

// upWithEnvSwapped runs up in wt, whose .env passes checkOwnEnv, after swap replaces .env while up waits for the lock
// with a link to a file that has COMPOSE_FILE (#114). Without the read's own check, up would read that file and fail on
// COMPOSE_FILE before its write could refuse the link, so the error tells where the link was refused.
func upWithEnvSwapped(t *testing.T, wt string, swap func(target, env string)) (target string, err error) {
	t.Helper()
	writeFakeSail(t, wt)
	env := filepath.Join(wt, ".env")
	writeFile(t, env, "APP_NAME=own\n")
	target = filepath.Join(t.TempDir(), "other.env")
	writeFile(t, target, "COMPOSE_FILE=other.yml\nAPP_NAME=other\n")
	old := upLock
	upLock = func() (func(), error) {
		if err := os.Remove(env); err != nil {
			t.Fatal(err)
		}
		swap(target, env)
		return lockRegistry()
	}
	t.Cleanup(func() { upLock = old })
	calls := captureRunner(t)
	captureStdout(t)
	captureStderr(t)
	err = cmdUp(nil)
	if len(*calls) != 0 {
		t.Errorf("sail ran: %v", *calls)
	}
	if b, _ := os.ReadFile(target); string(b) != "COMPOSE_FILE=other.yml\nAPP_NAME=other\n" {
		t.Errorf("the link target was rewritten: %q", b)
	}
	return target, err
}

func TestUpDoesNotReadALinkSwappedInAfterTheCheck(t *testing.T) {
	_, wt := setupWorktreeRepo(t)
	_, err := upWithEnvSwapped(t, wt, func(target, env string) { symlinkOrSkip(t, target, env) })
	if err == nil || !errors.Is(err, errEnvNotRegular) || errors.Is(err, errNotOwnFile) ||
		!strings.Contains(err.Error(), "symbolic link") || strings.Contains(err.Error(), "COMPOSE_FILE") {
		t.Fatalf("err = %v", err)
	}
}

func TestReadOwnEnv(t *testing.T) {
	dir := t.TempDir()
	if _, err := readOwnEnv(filepath.Join(dir, "missing")); !os.IsNotExist(err) {
		t.Errorf("missing file: err = %v", err)
	}
	real := filepath.Join(dir, "real")
	writeFile(t, real, "A=1\n")
	if e, err := readOwnEnv(real); err != nil {
		t.Errorf("cannot read a regular file: %v", err)
	} else if v, _ := e.Get("A"); v != "1" {
		t.Errorf("A=%q", v)
	}
	if trySymlink(t, real, filepath.Join(dir, "link")) {
		if _, err := readOwnEnv(filepath.Join(dir, "link")); !errors.Is(err, errEnvNotRegular) {
			t.Errorf("link: err = %v", err)
		}
	}
	if _, err := readOwnEnv(dir); !errors.Is(err, errEnvNotRegular) {
		t.Errorf("directory: err = %v", err)
	}
}

// containsNumber reports whether s holds n as a number of its own, not inside a longer name: the temporary
// directories that some outputs show have random letters and digits in their names.
func containsNumber(s, n string) bool {
	return regexp.MustCompile(`(^|[^0-9A-Za-z])` + regexp.QuoteMeta(n) + `([^0-9A-Za-z]|$)`).MatchString(s)
}

// registryOnlySetup records the worktree, an alias key of it is left out, another worktree and the main worktree's
// record with the worktree in its list; .env holds a name that does not match and an override key that rm refuses.
func registryOnlySetup(t *testing.T) (main, wt string, env []byte) {
	t.Helper()
	main, wt = setupWorktreeRepo(t)
	env = []byte("COMPOSE_PROJECT_NAME=app-feat-wsl123\nCOMPOSE_PROFILES=x\nAPP_PORT=81\n")
	if err := os.WriteFile(filepath.Join(wt, ".env"), env, 0o600); err != nil {
		t.Fatal(err)
	}
	saveRegistry(t, &Registry{
		Worktrees: map[string]map[string]int{wt: {"APP_PORT": 81}, "/other/wt": {"APP_PORT": 82}},
		Mains: map[string]MainRecord{main: {Ports: map[string]int{"APP_PORT": 80}, Defaults: map[string]int{"APP_PORT": 80},
			Worktrees: []string{"/other/wt", wt}}},
	})
	captureStderr(t)
	return main, wt, env
}

// withStdin replaces stdin with s and returns the reader, to check how much of it was read.
func withStdin(t *testing.T, s string) *strings.Reader {
	t.Helper()
	in := strings.NewReader(s)
	old := stdin
	stdin = in
	t.Cleanup(func() { stdin = old })
	return in
}

func TestRmRegistryOnlyReleasesOnlyTheRecord(t *testing.T) {
	for _, windows := range []bool{false, true} {
		t.Run(fmt.Sprintf("windows=%v", windows), func(t *testing.T) {
			main, wt, env := registryOnlySetup(t)
			nativeWindows = windows
			t.Cleanup(func() { nativeWindows = false })
			out := captureStdout(t)
			calls := captureRunner(t)
			in := withStdin(t, "y\n")
			fastLock(t, time.Second, time.Hour)
			if err := run("rm", []string{"--registry-only"}); err != nil {
				t.Fatal(err)
			}
			if in.Len() != 0 {
				t.Error("the prompt was not answered")
			}
			if len(*calls) != 0 {
				t.Errorf("commands ran: %v", *calls)
			}
			if b, err := os.ReadFile(filepath.Join(wt, ".env")); err != nil || !bytes.Equal(b, env) {
				t.Errorf(".env changed: %q, %v", b, err)
			}
			reg, err := loadRegistry()
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := reg.Worktrees[wt]; ok || reg.Worktrees["/other/wt"]["APP_PORT"] != 82 {
				t.Errorf("worktrees = %v", reg.Worktrees)
			}
			if rec := reg.Mains[main]; !slices.Equal(rec.Worktrees, []string{"/other/wt"}) || rec.Ports["APP_PORT"] != 80 {
				t.Errorf("main record = %+v", rec)
			}
			for _, want := range []string{
				fmt.Sprintf("This releases only the registry record of worktree %q (ports: APP_PORT=81).", wt),
				"`docker compose ls -a` lists them",
				"Release the record? [y/N] ",
				fmt.Sprintf("released the registry record of %q", wt),
			} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("output lacks %q:\n%s", want, out)
				}
			}
			if _, err := os.Lstat(lockFilePath(t)); !os.IsNotExist(err) {
				t.Errorf("the lock file is still there: %v", err)
			}
		})
	}
}

// The alias key and an alias in the main worktree's list are folded into root and released with it.
func TestRmRegistryOnlyReleasesAliases(t *testing.T) {
	main, wt, _ := registryOnlySetup(t)
	alias := filepath.Join(t.TempDir(), "alias")
	symlinkOrSkip(t, wt, alias)
	saveRegistry(t, &Registry{
		Worktrees: map[string]map[string]int{alias: {"APP_PORT": 81}, "/other/wt": {"APP_PORT": 82}},
		Mains:     map[string]MainRecord{main: {Ports: map[string]int{"APP_PORT": 80}, Worktrees: []string{alias, "/other/wt"}}},
	})
	out := captureStdout(t)
	calls := captureRunner(t)
	if err := cmdRm([]string{"--registry-only", "-y"}); err != nil {
		t.Fatal(err)
	}
	reg, _ := loadRegistry()
	if len(reg.Worktrees) != 1 || !slices.Equal(reg.Mains[main].Worktrees, []string{"/other/wt"}) || len(*calls) != 0 {
		t.Errorf("registry = %+v, calls = %v", reg, *calls)
	}
	if !strings.Contains(out.String(), "(ports: APP_PORT=81)") || strings.Contains(out.String(), "[y/N]") {
		t.Errorf("-y asked, or the ports of the alias are not shown:\n%s", out)
	}
}

// Only an entry in the main worktree's list is released too; its ports are shown as "-".
func TestRmRegistryOnlyReleasesAListEntry(t *testing.T) {
	main, wt, _ := registryOnlySetup(t)
	saveRegistry(t, &Registry{Mains: map[string]MainRecord{main: {Ports: map[string]int{"APP_PORT": 80}, Worktrees: []string{wt}}}})
	out := captureStdout(t)
	if err := cmdRm([]string{"-y", "--registry-only"}); err != nil {
		t.Fatal(err)
	}
	if reg, _ := loadRegistry(); len(reg.Mains[main].Worktrees) != 0 || reg.Mains[main].Ports["APP_PORT"] != 80 {
		t.Errorf("registry = %+v", reg)
	}
	if !strings.Contains(out.String(), "(ports: -)") {
		t.Errorf("output:\n%s", out)
	}
}

// Without a record there is nothing to ask: it says so, exits 0, reads no stdin and does not write the registry.
func TestRmRegistryOnlyWithoutARecord(t *testing.T) {
	_, wt, _ := registryOnlySetup(t)
	saveRegistry(t, &Registry{Worktrees: map[string]map[string]int{"/other/wt": {"APP_PORT": 82}}})
	p := mustRegistryPath(t)
	before, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t)
	in := withStdin(t, "y\n")
	if err := cmdRm([]string{"--registry-only"}); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("no registry record of %q to release\n", wt); out.String() != want {
		t.Errorf("output = %q, want %q", out, want)
	}
	after, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if in.Len() != 2 || !bytes.Equal(before, after) || fi.ModTime().After(old.Add(time.Minute)) {
		t.Errorf("stdin read or the registry written")
	}
	// No lock is taken either: one that another run holds does not matter.
	fastLock(t, 50*time.Millisecond, time.Hour)
	plantLock(t, 0)
	if err := cmdRm([]string{"--registry-only"}); err != nil {
		t.Errorf("a held lock stops it: %v", err)
	}
}

// Refusals come before the prompt: nothing is read from stdin, no command runs and the registry stays.
func TestRmRegistryOnlyRefusesBeforeThePrompt(t *testing.T) {
	main, wt, _ := registryOnlySetup(t)
	calls := captureRunner(t)
	captureStdout(t)
	check := func(name, want string, args ...string) {
		t.Helper()
		in := withStdin(t, "y\n")
		err := cmdRm(args)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v", name, err)
		}
		if in.Len() != 2 || len(*calls) != 0 {
			t.Errorf("%s: stdin read or a command ran", name)
		}
		if reg, _ := loadRegistry(); reg == nil || reg.Worktrees[wt]["APP_PORT"] != 81 {
			t.Errorf("%s: the registry changed", name)
		}
	}
	check("unknown argument", "unknown argument: --bogus", "--registry-only", "--bogus")
	t.Chdir(main)
	check("main worktree", "cannot run in the main worktree", "--registry-only")
	t.Chdir(wt)
	p := mustRegistryPath(t)
	good, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, p, "{broken")
	in := withStdin(t, "y\n")
	if err := cmdRm([]string{"--registry-only"}); err == nil || !strings.Contains(err.Error(), "failed to parse") || in.Len() != 2 {
		t.Errorf("a broken registry: err = %v, stdin read = %v", err, in.Len() != 2)
	}
	writeFile(t, p, string(good))
	// Outside a repository there is no project to look up (the README's hand edit is for such a case).
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(empty)
	check("outside a repository", "inside a git repository", "--registry-only")
	t.Chdir(wt)
	writeFile(t, p, string(good))
	if err := run("rm", []string{"--registry-only", "--help"}); err == nil {
		t.Error("--help next to --registry-only is not refused")
	}
}

// The guards of down -v do not apply: no .env, a broken configuration, the name and the override keys (set up by
// registryOnlySetup) do not stop it.
func TestRmRegistryOnlyNeedsNoEnvNorConfiguration(t *testing.T) {
	_, wt, _ := registryOnlySetup(t)
	if err := os.Remove(filepath.Join(wt, ".env")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(wt, configName), "{broken")
	captureStdout(t)
	if err := cmdRm([]string{"--registry-only", "-y"}); err != nil {
		t.Fatal(err)
	}
	if reg, _ := loadRegistry(); len(reg.Worktrees[wt]) != 0 {
		t.Errorf("not released: %v", reg.Worktrees)
	}
	if _, err := os.Lstat(filepath.Join(wt, ".env")); !os.IsNotExist(err) {
		t.Errorf(".env was created: %v", err)
	}
}

func TestRmRegistryOnlyAbortsOnNo(t *testing.T) {
	_, wt, _ := registryOnlySetup(t)
	out := captureStdout(t)
	withStdin(t, "n\n")
	if err := cmdRm([]string{"--registry-only"}); err != nil {
		t.Fatal(err)
	}
	if reg, _ := loadRegistry(); reg.Worktrees[wt]["APP_PORT"] != 81 || !strings.Contains(out.String(), "aborted") {
		t.Errorf("released after no: %v\n%s", reg.Worktrees, out)
	}
}

// The registry is updated under the lock: a lock another run holds stops it with nothing released, and a record that
// changed between the prompt and the lock is not released, as the user did not confirm it.
func TestRmRegistryOnlyLock(t *testing.T) {
	_, wt, _ := registryOnlySetup(t)
	captureStdout(t)
	fastLock(t, 50*time.Millisecond, time.Hour)
	plantLock(t, 0)
	withStdin(t, "")
	err := cmdRm([]string{"--registry-only", "-y"})
	if err == nil || !strings.Contains(err.Error(), "nothing was released") || !strings.Contains(err.Error(), "locked by another") {
		t.Fatalf("err = %v", err)
	}
	if reg, _ := loadRegistry(); reg.Worktrees[wt]["APP_PORT"] != 81 {
		t.Errorf("the registry changed: %v", reg.Worktrees)
	}
	if err := os.Remove(lockFilePath(t)); err != nil {
		t.Fatal(err)
	}

	// Another up records other ports while the prompt waits.
	stdin = &hookReader{in: strings.NewReader("y\n"), f: func() {
		saveRegistry(t, &Registry{Worktrees: map[string]map[string]int{wt: {"APP_PORT": 83}}})
	}}
	err = cmdRm([]string{"--registry-only"})
	if err == nil || !strings.Contains(err.Error(), "changed after the prompt") {
		t.Fatalf("err = %v", err)
	}
	if reg, _ := loadRegistry(); reg.Worktrees[wt]["APP_PORT"] != 83 {
		t.Errorf("the newer record was released: %v", reg.Worktrees)
	}
	if _, err := os.Lstat(lockFilePath(t)); !os.IsNotExist(err) {
		t.Errorf("the lock file is still there: %v", err)
	}
}

func TestRmRegistryOnlyInABareLayout(t *testing.T) {
	_, _, wt := setupBareWorktreeRepo(t)
	saveRegistry(t, &Registry{Worktrees: map[string]map[string]int{wt: {"APP_PORT": 81}}})
	captureStdout(t)
	captureStderr(t)
	if err := cmdRm([]string{"--registry-only", "-y"}); err != nil {
		t.Fatal(err)
	}
	if reg, _ := loadRegistry(); len(reg.Worktrees) != 0 || len(reg.Mains) != 0 {
		t.Errorf("registry = %+v", reg)
	}
}

// clearDroppedEnv unsets, for the rest of the test, every variable that cleanEnv would drop for drop, so that a
// COMPOSE_* variable of the machine running the tests does not reach env's warning.
func clearDroppedEnv(t *testing.T, drop ...string) {
	t.Helper()
	for _, k := range droppedNames(os.Environ(), drop) {
		t.Setenv(k, "") // restores the old value afterwards
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
}

// env writes what up writes and runs nothing, also without vendor/bin/sail; a later up keeps the same ports (#164).
func TestEnvWritesEnvAndRegistryWithoutSail(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeFile(t, filepath.Join(main, ".env"), "APP_URL=http://localhost\n")
	clearDroppedEnv(t, "APP_PORT")
	calls := captureRunner(t)
	out := captureStdout(t)
	errOut := captureStderr(t)
	if _, err := os.Stat(filepath.Join(wt, "vendor", "bin", "sail")); !os.IsNotExist(err) {
		t.Fatalf("vendor/bin/sail exists: %v", err)
	}
	if err := cmdEnv(nil); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 0 {
		t.Errorf("env ran %v", *calls)
	}
	e, err := readEnv(filepath.Join(wt, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	proj := projectName(main, wt, wt)
	port, _ := e.Get("APP_PORT")
	if v, _ := e.Get("COMPOSE_PROJECT_NAME"); v != proj {
		t.Errorf("COMPOSE_PROJECT_NAME=%q", v)
	}
	if v, _ := e.Get("SESSION_COOKIE"); v != proj+"-session" {
		t.Errorf("SESSION_COOKIE=%q", v)
	}
	if u, _ := e.Get("APP_URL"); u != "http://localhost:"+port {
		t.Errorf("APP_URL=%q, APP_PORT=%q", u, port)
	}
	reg, err := loadRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if p := reg.Worktrees[wt]["APP_PORT"]; port == "" || port == "80" || strconv.Itoa(p) != port {
		t.Errorf("APP_PORT=%q, registry = %v", port, reg.Worktrees)
	}
	want := "created .env (copied from the main worktree)\n  APP_PORT=" + port + "\n" +
		fmt.Sprintf("run docker compose in %q\n", wt)
	if out.String() != want || errOut.Len() != 0 {
		t.Errorf("stdout = %q, stderr = %q", out.String(), errOut.String())
	}
	writeFakeSail(t, wt)
	if err := cmdUp(nil); err != nil {
		t.Fatal(err)
	}
	e, err = readEnv(filepath.Join(wt, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := e.Get("APP_PORT"); v != port || len(*calls) != 1 {
		t.Errorf("up after env: APP_PORT=%q (was %q), calls = %v", v, port, *calls)
	}
}

// expectEnvWroteNothing checks that env left no .env and no registry behind and ran nothing.
func expectEnvWroteNothing(t *testing.T, wt string, calls *[]call) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(wt, ".env")); !os.IsNotExist(err) {
		t.Errorf(".env was written: %v", err)
	}
	reg := mustRegistryPath(t)
	for _, p := range []string{reg, reg + ".lock"} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("%s was written: %v", p, err)
		}
	}
	if len(*calls) != 0 {
		t.Errorf("calls = %v", *calls)
	}
}

func TestEnvRefusesArgumentsAndTheMainWorktree(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	calls := captureRunner(t)
	captureStdout(t)
	if err := cmdEnv([]string{"-d"}); err == nil || err.Error() != "unknown argument: -d" {
		t.Errorf("an argument: %v", err)
	}
	expectEnvWroteNothing(t, wt, calls)
	t.Chdir(main)
	if err := cmdEnv(nil); err == nil || !strings.Contains(err.Error(), "cannot run in the main worktree") {
		t.Errorf("the main worktree: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(main, ".env")); !os.IsNotExist(err) {
		t.Errorf("the main's .env was written: %v", err)
	}
	expectEnvWroteNothing(t, wt, calls)
}

func TestEnvRefusesNativeWindows(t *testing.T) {
	_, wt := setupWorktreeRepo(t)
	calls := captureRunner(t)
	nativeWindows = true
	t.Cleanup(func() { nativeWindows = false })
	for _, where := range []string{wt, t.TempDir()} { // outside a repository too: git is not asked first
		t.Chdir(where)
		if err := cmdEnv(nil); err == nil || !strings.Contains(err.Error(), "env does not run on native Windows") ||
			!strings.Contains(err.Error(), "inside WSL2") {
			t.Errorf("in %s: %v", where, err)
		}
	}
	expectEnvWroteNothing(t, wt, calls)
}

// env refuses the keys up refuses, and names itself in the refusal.
func TestEnvRefusesOverrideKeys(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	calls := captureRunner(t)
	captureStdout(t)
	writeFile(t, filepath.Join(main, ".env"), "SAIL_FILES=x.yaml\n")
	err := cmdEnv(nil)
	if want := overrideError("env", "SAIL_FILES", envFromMain); err == nil || err.Error() != want.Error() ||
		!strings.Contains(err.Error(), "so env cannot continue") || !strings.Contains(err.Error(), "run env again") {
		t.Errorf("copied from the main: %v", err)
	}
	expectEnvWroteNothing(t, wt, calls)
	writeFile(t, filepath.Join(wt, ".env"), "COMPOSE_FILE=x.yaml\n")
	err = cmdEnv(nil)
	if want := overrideError("env", "COMPOSE_FILE", envOwn); err == nil || err.Error() != want.Error() {
		t.Errorf("own .env: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(wt, ".env")); string(b) != "COMPOSE_FILE=x.yaml\n" {
		t.Errorf(".env was changed: %q", b)
	}
	if reg, err := loadRegistry(); err != nil || len(reg.Worktrees) != 0 {
		t.Errorf("registry = %v, %v", reg, err)
	}
}

// The user's own docker compose takes a COMPOSE_* or port variable of the environment over .env, so env names them,
// never their values (#164).
func TestEnvWarnsAboutVariablesThatOverrideEnv(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeFile(t, filepath.Join(main, ".env"), "APP_NAME=x\n")
	clearDroppedEnv(t, "APP_PORT")
	t.Setenv("COMPOSE_FILE", "secret-compose-value")
	t.Setenv("app_port", "secret-port-value") // Windows compares names case-insensitively
	t.Setenv("DOCKER_HOST", "secret-docker-value")
	captureRunner(t)
	out := captureStdout(t)
	errOut := captureStderr(t)
	if err := cmdEnv(nil); err != nil {
		t.Fatal(err)
	}
	w := errOut.String()
	if !strings.HasPrefix(w, "warning: the environment sets ") || !strings.Contains(w, "COMPOSE_FILE") ||
		!strings.Contains(strings.ToUpper(w), "APP_PORT") || strings.Contains(w, "DOCKER_HOST") ||
		!strings.Contains(w, "; unset them before") || strings.Count(w, "\n") != 1 {
		t.Errorf("warning = %q", w)
	}
	if strings.Contains(w+out.String(), "secret-") {
		t.Errorf("a value was printed: stdout = %q, stderr = %q", out.String(), w)
	}
	if e, err := readEnv(filepath.Join(wt, ".env")); err != nil {
		t.Fatal(err)
	} else if v, _ := e.Get("APP_PORT"); v == "" || strings.Contains(v, "secret") {
		t.Errorf("APP_PORT=%q", v)
	}
}

// up runs Sail under cleanEnv, so the variables env warns about do not reach it and up does not warn.
func TestUpDoesNotWarnAboutVariablesThatOverrideEnv(t *testing.T) {
	main, wt := setupWorktreeRepo(t)
	writeFile(t, filepath.Join(main, ".env"), "APP_NAME=x\n")
	writeFakeSail(t, wt)
	t.Setenv("COMPOSE_FILE", "x.yaml")
	t.Setenv("APP_PORT", "1")
	calls := captureRunner(t)
	captureStdout(t)
	errOut := captureStderr(t)
	if err := cmdUp(nil); err != nil {
		t.Fatal(err)
	}
	if errOut.Len() != 0 || len(*calls) != 1 {
		t.Errorf("stderr = %q, calls = %v", errOut.String(), *calls)
	}
}

func TestDroppedNames(t *testing.T) {
	environ := []string{"compose_file=a", "COMPOSE_FILE=b", "PATH=x", "=C:=C:\\", "SAIL_FILES=y", "app_port=1",
		"APP_PORT=2", "app_port=3", "DOCKER_HOST=z", "COMPOSE_PROFILES=", "SAIL_FILES_X=w"}
	got := droppedNames(environ, []string{"APP_PORT"})
	want := []string{"APP_PORT", "COMPOSE_FILE", "COMPOSE_PROFILES", "SAIL_FILES", "app_port", "compose_file"}
	if !slices.Equal(got, want) {
		t.Errorf("droppedNames = %q, want %q", got, want)
	}
	if got := droppedNames([]string{"PATH=x", "=C:=C:\\"}, nil); len(got) != 0 {
		t.Errorf("droppedNames = %q", got)
	}
	// The same rule as filterEnv: what it keeps is exactly what droppedNames does not name.
	for _, kv := range filterEnv(environ, []string{"APP_PORT"}) {
		if k, _, _ := strings.Cut(kv, "="); slices.Contains(want, k) {
			t.Errorf("filterEnv kept %s", kv)
		}
	}
}

func TestRefsAbove(t *testing.T) {
	names := []string{"APP_PORT", "DB_PORT"}
	for _, tc := range []struct {
		name, env string
		want      []string
	}{
		{"braces above", "URL=http://h:${APP_PORT}/x\nAPP_PORT=81\nDB_PORT=3307\n", []string{"APP_PORT"}},
		{"plain above", "URL=http://h:$APP_PORT/x\nAPP_PORT=81\n", []string{"APP_PORT"}},
		{"default above", "URL=${DB_PORT:-3306}\nDB_PORT=3307\n", []string{"DB_PORT"}},
		{"operators", "A=${APP_PORT-1}\nB=${DB_PORT:?x}\nAPP_PORT=81\nDB_PORT=3307\n", []string{"APP_PORT", "DB_PORT"}},
		{"nested", "A=${OTHER:-${DB_PORT}}\nDB_PORT=3307\n", []string{"DB_PORT"}},
		{"double-quoted", "A=\"h:${APP_PORT}\"\nAPP_PORT=81\n", []string{"APP_PORT"}},
		{"export prefix", "export A=${APP_PORT}\nexport APP_PORT=81\n", []string{"APP_PORT"}},
		{"order of names, once", "A=${DB_PORT}${APP_PORT}\nB=$DB_PORT\nAPP_PORT=81\nDB_PORT=3307\n",
			[]string{"APP_PORT", "DB_PORT"}},
		{"no line sets it", "A=${APP_PORT}\n", []string{"APP_PORT"}},
		{"continuation line", "A=\"one\nsecret-part=${APP_PORT}\n\"\nAPP_PORT=81\n", []string{"APP_PORT"}},
		{"crlf", "A=${APP_PORT}\r\nAPP_PORT=81\r\n", []string{"APP_PORT"}},
		{"below", "APP_PORT=81\nA=${APP_PORT}\n", nil},
		{"single-quoted", "A='h:${APP_PORT}'\nB= \t'$APP_PORT'\nAPP_PORT=81\n", nil},
		{"single-quoted crlf", "A='${APP_PORT}'\r\nAPP_PORT=81\r\n", nil},
		{"other variable", "A=${OTHER}:$APP_PORTX:${APP_PORT_2}\nAPP_PORT=81\n", nil},
		{"case differs", "A=${app_port}\nAPP_PORT=81\n", nil},
		{"comment line", "# A=${APP_PORT}\n  #${DB_PORT}\nAPP_PORT=81\nDB_PORT=3307\n", nil},
		{"key part", "${APP_PORT}=x\nAPP_PORT=81\n", nil},
		{"port lines Set wrote", "APP_PORT=81\nDB_PORT=3307\n", nil},
	} {
		e, err := parseEnv(strings.NewReader(tc.env))
		if err != nil {
			t.Fatal(err)
		}
		if got := e.refsAbove(names); !slices.Equal(got, tc.want) {
			t.Errorf("%s: refsAbove = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestPortRefWarningNamesOnly(t *testing.T) {
	one := portRefWarning([]string{"APP_PORT"})
	if !strings.HasPrefix(one, ".env refers to APP_PORT above the line that sets it, ") ||
		!strings.Contains(one, "set it above every line that refers to it,") {
		t.Errorf("one name: %q", one)
	}
	two := portRefWarning([]string{"APP_PORT", "DB_PORT"})
	if !strings.HasPrefix(two, ".env refers to APP_PORT, DB_PORT above the lines that set them, ") ||
		!strings.Contains(two, "set them above every line that refers to them,") {
		t.Errorf("two names: %q", two)
	}
	if got := portRefWarning([]string{"A\u0007B"}); !strings.HasPrefix(got, ".env refers to A\\aB ") {
		t.Errorf("a control character is not escaped: %q", got)
	}
}

// env and up warn about a port variable that .env refers to above the line that sets it, naming the variable only,
// and change nothing else (#169).
func TestEnvWarnsAboutPortReferencesAboveTheirDefinition(t *testing.T) {
	warning := "warning: " + portRefWarning([]string{"APP_PORT"}) + "\n"
	for _, tc := range []struct {
		name, mainEnv string
		warns         bool
	}{
		{"above", "DB_URL=mysql://u:secret@127.0.0.1:${APP_PORT}/db\nAPP_PORT=80\n", true},
		{"appended", "DB_URL=mysql://u:secret@127.0.0.1:${APP_PORT}/db\n", true},
		{"continuation line", "KEY=\"one\nsecret-part=${APP_PORT}\n\"\nAPP_PORT=80\n", true},
		{"below", "APP_PORT=80\nDB_URL=mysql://u:secret@127.0.0.1:${APP_PORT}/db\n", false},
		{"single-quoted", "DB_URL='mysql://u:secret@127.0.0.1:${APP_PORT}/db'\nAPP_PORT=80\n", false},
		{"other variable", "DB_URL=mysql://u:secret@127.0.0.1:${DB_PORT}/db\nAPP_PORT=80\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			main, wt := setupWorktreeRepo(t)
			writeFile(t, filepath.Join(main, ".env"), tc.mainEnv)
			clearDroppedEnv(t, "APP_PORT")
			captureRunner(t)
			out := captureStdout(t)
			errOut := captureStderr(t)
			if err := cmdEnv(nil); err != nil {
				t.Fatalf("env failed: %v", err)
			}
			got, err := readEnv(filepath.Join(wt, ".env"))
			if err != nil {
				t.Fatal(err)
			}
			port, _ := got.Get("APP_PORT")
			// The written .env is the source with up's keys set, nothing else.
			want, err := parseEnv(strings.NewReader(tc.mainEnv))
			if err != nil {
				t.Fatal(err)
			}
			proj := projectName(main, wt, wt)
			want.Set("APP_PORT", port)
			want.Set("COMPOSE_PROJECT_NAME", proj)
			want.Set("SESSION_COOKIE", sessionCookieName(proj))
			if !slices.Equal(got.lines, want.lines) {
				t.Errorf(".env = %q, want %q", got.lines, want.lines)
			}
			wantOut := "created .env (copied from the main worktree)\n  APP_PORT=" + port + "\n" +
				fmt.Sprintf("run docker compose in %q\n", wt)
			if out.String() != wantOut {
				t.Errorf("stdout = %q, want %q", out.String(), wantOut)
			}
			wantErr := ""
			if tc.warns {
				wantErr = warning
			}
			if errOut.String() != wantErr {
				t.Errorf("stderr = %q, want %q", errOut.String(), wantErr)
			}
		})
	}
}

func TestUpWarnsAboutPortReferencesAboveTheirDefinition(t *testing.T) {
	_, out, errOut := upWithMainEnv(t, "DB_URL=mysql://u:secret@127.0.0.1:${APP_PORT}/db\nAPP_PORT=80\n")
	if want := "warning: " + portRefWarning([]string{"APP_PORT"}) + "\n"; errOut.String() != want {
		t.Errorf("stderr = %q, want %q", errOut.String(), want)
	}
	if strings.Contains(out.String(), "warning") {
		t.Errorf("stdout = %q", out.String())
	}
	_, _, errOut = upWithMainEnv(t, "APP_PORT=80\nDB_URL=mysql://u:secret@127.0.0.1:${APP_PORT}/db\n")
	if errOut.Len() != 0 {
		t.Errorf("a reference below its definition: stderr = %q", errOut.String())
	}
}

// The order of env's warnings stays: SANCTUM_STATEFUL_DOMAINS, then port references, then the environment.
func TestEnvWarningOrder(t *testing.T) {
	main, _ := setupWorktreeRepo(t)
	writeFile(t, filepath.Join(main, ".env"), "APP_URL=http://store.test\n"+sanctumKey+"=${APP_HOST},localhost\n"+
		"DB_URL=x:${APP_PORT}\nAPP_PORT=80\n")
	clearDroppedEnv(t, "APP_PORT")
	t.Setenv("APP_PORT", "9999")
	captureRunner(t)
	captureStdout(t)
	errOut := captureStderr(t)
	if err := cmdEnv(nil); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(errOut.String(), "\n"), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], sanctumKey) ||
		lines[1] != "warning: "+portRefWarning([]string{"APP_PORT"}) || !strings.Contains(lines[2], "the environment sets APP_PORT") {
		t.Errorf("stderr = %q", errOut.String())
	}
}
