package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

func cwd() (string, error) { return os.Getwd() }

func cmdInit(args []string) error {
	// init replaces .sail-worktree.json, so a mistyped option must not run it (run answers -h and --help).
	composeOnly := false
	for _, a := range args {
		if a != "--compose-only" {
			return fmt.Errorf("unknown argument: %s", a)
		}
		composeOnly = true
	}
	dir, err := cwd()
	if err != nil {
		return err
	}
	wtTop, prefix, err := worktreeRootAndPrefix(dir)
	if err != nil {
		return fmt.Errorf("run this inside a git repository: %w", err)
	}
	var root string
	var cand *candidate
	newProject := false
	if composeOnly {
		// A project directory here is taken as plain init would take it; only a compose file alone makes a new one.
		if root, cand, err = findProjectHere(wtTop, prefix, configOrLaravel); err == nil && cand == nil {
			root, cand, err = findProjectHere(wtTop, prefix, markerIn(composeNames))
			newProject = cand != nil
		}
	} else {
		root, cand, err = findProject(wtTop, prefix, configOrLaravel)
	}
	if err != nil {
		return err
	}
	if cand == nil {
		if composeOnly {
			return fmt.Errorf("no compose file (%s) found in %q; --compose-only looks only in the current directory", strings.Join(composeNames, ", "), filepath.Join(wtTop, filepath.FromSlash(strings.TrimSuffix(prefix, "/"))))
		}
		return projectNotFoundError(wtTop, prefix)
	}
	path := filepath.Join(root, configName)
	compose, existed, old := initCompose(root, cand.marker)
	if compose == "" {
		return fmt.Errorf("no compose file (%s) found in %q", strings.Join(composeNames, ", "), root)
	}
	cfg, err := detectConfig(root, compose)
	if err != nil {
		return err
	}
	if len(cfg.PortVars) == 0 {
		return noPortVarError(filepath.Join(root, compose))
	}
	data, _ := json.MarshalIndent(cfg, "", initIndent(wtTop, root, old))
	// The project directory may be any subdirectory, so never write through a link placed there.
	if err := writeFileNoFollow(path, append(data, '\n'), 0o644); err != nil {
		if errors.Is(err, errNotOwnFile) {
			return fmt.Errorf("%w; replace it with a real file", err)
		}
		return err
	}
	if existed {
		fmt.Printf("updated %q (detected from %s; edits made by hand are replaced)\n", path, compose)
	} else {
		fmt.Printf("created %q\n", path)
	}
	if _, laravel, err := isLaravelProject(root); err != nil || !laravel {
		// Without artisan the other commands find this directory only through the file, so deleting it does not go
		// back to detection.
		fmt.Println("commit it to share it with all worktrees; without it, this directory is not a project")
	} else {
		fmt.Println("commit it to share it with all worktrees, or delete it to go back to detection")
	}
	for _, v := range cfg.PortVars {
		fmt.Printf("  %s (default %d)\n", v.Name, v.Default)
	}
	if newProject {
		warnProjectAbove(wtTop, prefix, root)
	}
	return nil
}

func noPortVarError(compose string) error {
	return fmt.Errorf("no port variable found in %q (a host port mapping such as '${APP_PORT:-80}:80'); add one to the compose file, or write %s by hand (see README)", compose, configName)
}

// initCompose picks the compose file init detects from. An existing .sail-worktree.json is read best effort only to
// keep its compose value; a value that is unsafe or does not open as a regular file falls back to the standard names
// (the write refuses a linked or non-regular .sail-worktree.json later). existed reports a file to be replaced, and
// content is what was read of it, for its indentation.
func initCompose(root, marker string) (compose string, existed bool, content []byte) {
	if marker != configName {
		return marker, false, nil
	}
	b, err := readSmallFile(filepath.Join(root, configName))
	if err == nil {
		var old Config
		if json.Unmarshal(b, &old) == nil && !unsafeComposePath(old.Compose) {
			if _, err := readSmallFile(filepath.Join(root, old.Compose)); err == nil {
				return old.Compose, true, b
			}
		}
	}
	if name, ok, err := findMarker(root, composeNames); err == nil && ok {
		return name, true, b
	}
	return "", true, b
}

// initIndent picks the indentation of the .sail-worktree.json init writes: what .editorconfig says (the project's
// declared style, so a file an older init wrote with two spaces is fixed), else that of the file it replaces, else two
// spaces. An .editorconfig that cannot be read is skipped with a warning; it never fails init.
func initIndent(wtTop, root string, old []byte) string {
	indent, err := editorconfigIndent(wtTop, root, configName)
	if err != nil {
		fmt.Fprintf(stderr, "warning: .editorconfig not used: %s\n", escapeControl(err.Error()))
	}
	if indent == "" {
		indent = existingIndent(old)
	}
	if indent == "" {
		indent = "  "
	}
	return indent
}

// ctx is the information shared by the commands that run inside a worktree.
// root and main are the project directories of this worktree and of the main worktree; wtTop and mainTop are the
// roots of the two worktrees. All of them are real paths. In a bare layout (bare) mainTop is the bare repository and
// main is empty, because there is no main worktree checkout: check bare before using main. The configuration is read
// through config() (stop and rm: teardownConfig()), because a configuration error is reported only after the
// main-worktree refusal.
type ctx struct {
	root, main     string
	wtTop, mainTop string
	bare           bool // the first listed worktree is a bare repository: no main worktree to record or copy from
	detected       bool // no .sail-worktree.json: compose file and port variables were detected
	cfg            *Config
	cfgErr         error
	teardown       *Config // the detected configuration despite a reserved name, for stop and rm only
}

func (c *ctx) config() (*Config, error) { return c.cfg, c.cfgErr }

// teardownConfig is config() for stop and rm. A reserved name found by detection does not block them: they write no
// port variable, so the name cannot reach .env, and stopping or removing what runs should not wait for the compose
// file to be fixed. stop still drops every detected name from sail's environment, and rm from docker's. A
// .sail-worktree.json that lists a reserved name stays an error for them too, as a broken file always was.
func (c *ctx) teardownConfig() (*Config, error) {
	if c.teardown != nil {
		return c.teardown, nil
	}
	return c.config()
}

func loadCtx() (*ctx, error) {
	dir, err := cwd()
	if err != nil {
		return nil, err
	}
	wtTop, prefix, err := worktreeRootAndPrefix(dir)
	if err != nil {
		return nil, fmt.Errorf("run this inside a git repository: %w", err)
	}
	mainTop, bare, err := mainWorktree(wtTop)
	if err != nil {
		return nil, err
	}
	root, cand, detected, err := lookupProject(wtTop, prefix)
	if err != nil {
		return nil, err
	}
	main := ""
	if !bare {
		if main, err = counterpart(mainTop, cand.rel); err != nil {
			return nil, err
		}
	}
	c := &ctx{root: root, main: main, wtTop: wtTop, mainTop: mainTop, bare: bare, detected: detected}
	if detected {
		c.cfg, c.cfgErr = detectConfig(root, cand.marker)
		var re *reservedPortVarError
		if errors.As(c.cfgErr, &re) {
			c.teardown = re.detected
		}
	} else {
		c.cfg, c.cfgErr = loadConfig(root)
	}
	if cand.rel != strings.TrimSuffix(prefix, "/") {
		fmt.Fprintf(stderr, "project directory: %q\n", root)
	}
	return c, nil
}

// isMain reports whether the command runs in the main worktree. The worktree roots decide; comparing the project
// directories as well is defense in depth, because up and rm must never touch the main worktree. In a bare layout
// neither holds (git has no worktree root in a bare repository, and main is empty), so every worktree is a linked one.
func (c *ctx) isMain() bool { return c.wtTop == c.mainTop || c.root == c.main }

var nonSlug = regexp.MustCompile(`[^a-z0-9_-]+`)

// fallbackSlug replaces a slug that is empty after trimming (worktree names without an ASCII letter or digit):
// compose refuses a project name that does not start with [a-z0-9], such as "-<hash>".
const fallbackSlug = "wt"

// projectName is the compose project name: a slug of the two worktree names and a hash of the project directory.
// For a project at the worktree root (root == wtTop) it equals the name older versions computed, so rm keeps working;
// only an empty slug, which gave a name compose refused, is replaced.
func projectName(mainTop, wtTop, root string) string {
	sum := sha1.Sum([]byte(root))
	slug := nonSlug.ReplaceAllString(strings.ToLower(filepath.Base(mainTop)+"-"+filepath.Base(wtTop)), "-")
	slug = strings.Trim(slug, "-_")
	if slug == "" {
		slug = fallbackSlug
	}
	return slug + "-" + hex.EncodeToString(sum[:])[:6]
}

func (c *ctx) projectName() string { return projectName(c.mainTop, c.wtTop, c.root) }

// sessionCookieName is the per-worktree session cookie name. localhost shares cookies across ports, so the name is
// derived from the project name to keep logins of other worktrees and projects from mixing.
func sessionCookieName(proj string) string { return proj + "-session" }

// runner runs an external command. Tests replace it.
var runner = runCmdEnv

// upLock takes the registry lock for up and env; tests replace it to act between the reads before it and the lock.
var upLock = lockRegistry

// nativeWindows is true on native Windows (not in WSL2, where the build is linux). Tests replace it.
var nativeWindows = runtime.GOOS == "windows"

// nativeWindowsError refuses up, env and stop on native Windows. There os/exec runs Composer's vendor\bin\sail.bat,
// which runs bash through cmd.exe: cmd.exe looks for it in the project directory before PATH, so a bash.exe, bash.cmd or
// the like there would run on the host, and Sail's own script stops at its OS check in Git Bash, MSYS2 or Cygwin anyway
// (Sail supports Windows only through WSL2). env runs no Sail but is refused too, because the registry on Windows is
// not the one up inside WSL2 uses (#136). It comes before anything is read or written, so nothing is left behind.
func nativeWindowsError(command string) error {
	if !nativeWindows {
		return nil
	}
	return fmt.Errorf("%s does not run on native Windows: Laravel Sail supports Windows only through WSL2; "+
		"run the Linux build of sail-worktree inside WSL2", command)
}

func cmdUp(args []string) error {
	c, cfg, err := writePorts("up", true)
	if err != nil {
		return err
	}
	return runSail(c.root, cfg, append([]string{"up"}, args...))
}

// cmdEnv does what up does up to the saved registry and runs no Sail, for a project that runs docker compose itself.
func cmdEnv(args []string) error {
	// Like init, a mistyped option must not run it (run answers -h and --help); this reads and writes nothing.
	if len(args) > 0 {
		return fmt.Errorf("unknown argument: %s", args[0])
	}
	c, cfg, err := writePorts("env", false)
	if err != nil {
		return err
	}
	// Nothing runs under cleanEnv here: the user's own docker compose takes these over .env. Names only, never values.
	if names := droppedNames(os.Environ(), cfg.portVarNames()); len(names) > 0 {
		for i, n := range names {
			names[i] = cell(n)
		}
		pronoun := "it"
		if len(names) > 1 {
			pronoun = "them"
		}
		fmt.Fprintf(stderr, "warning: the environment sets %s, which docker compose takes over .env; "+
			"unset %s before running docker compose\n", strings.Join(names, ", "), pronoun)
	}
	fmt.Fprintf(stdout, "run docker compose in %q\n", c.root)
	return nil
}

// writePorts is what up and env share, in up's order: every refusal, the reads before the lock, the allocation, the
// writes of .env and the registry and the printed summary. command names the command in its refusals; requireSail is
// up's refusal of a directory without vendor/bin/sail, made right before the first write. The lock is released when it
// returns.
func writePorts(command string, requireSail bool) (*ctx, *Config, error) {
	if err := nativeWindowsError(command); err != nil {
		return nil, nil, err
	}
	c, err := loadCtx()
	if err != nil {
		return nil, nil, err
	}
	if c.isMain() {
		return nil, nil, fmt.Errorf("cannot run in the main worktree; run it in a worktree you have created")
	}
	cfg, err := c.config()
	if err != nil {
		return nil, nil, err
	}
	if c.detected && len(cfg.PortVars) == 0 {
		return nil, nil, noPortVarError(filepath.Join(c.root, cfg.Compose))
	}
	envPath := filepath.Join(c.root, ".env")
	if err := checkOwnEnv(envPath); err != nil {
		return nil, nil, err
	}
	// The main's .env is read before the lock, so that a slow drive does not keep other runs waiting, and its base
	// record before the .env (see recordMainRead). This registry is used only for that and to find alias keys.
	pre, err := loadRegistry()
	if err != nil {
		return nil, nil, err
	}
	var (
		base                 MainRecord
		baseHad              bool
		mainP, mainDefaults  map[string]int
		mainEnvOK, mainFound bool
	)
	if !c.bare { // a bare layout has no main worktree checkout to read or record (c.main is empty there)
		base, baseHad = pre.Mains[c.main]
		mainP, mainDefaults, mainEnvOK, mainFound = mainPorts(c.main, cfg.PortVars)
		if mainFound && !mainEnvOK {
			warnMainEnv(c.main)
		}
	}
	// The variables the record keeps although this configuration lacks them are read with the record's defaults, so
	// that recordMainRead can refresh them too. It is a second read of the same .env, made only when there are such
	// variables; both reads come after pre.
	var kept map[string]int
	keptOK := false
	if mainFound && baseHad && hasOtherKeys(base.Defaults, mainDefaults) {
		kept, _, keptOK = mainEnvPorts(c.main, base.Defaults)
	}
	aliases := pre.aliasesOf(c.root, c.main)
	// The source of a new .env is read before the lock too. The worktree's own .env is still read under it, so a
	// concurrent up in this worktree is not overwritten; if it is gone by then, the source is read there after all. An
	// error other than not-exist is left to that read.
	var preSrcEnv *envFile
	var preSrc envSource
	if _, err := os.Lstat(envPath); os.IsNotExist(err) {
		if preSrcEnv, preSrc, err = readCopySource(c); err != nil {
			return nil, nil, err
		}
	}
	// Reading the registry, choosing ports, writing .env and saving are one step: another up that read the registry
	// meanwhile would choose the same ports. The lock is released when this returns, before up runs sail, which can
	// take minutes.
	unlock, err := upLock()
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	reg, err := loadRegistry()
	if err != nil {
		return nil, nil, err
	}
	// Before allocatePorts, adopt the keys an older version recorded under an alias path (saved when up succeeds). In a
	// bare layout c.main is empty, so only the worktrees keys are folded.
	reg.migrateAliases(c.root, c.main, aliases)
	// Keep the main worktree's ports free as well: it uses them without a port record of its own (never in a bare
	// layout: mainFound stays false there).
	if mainFound {
		reg.recordMainRead(c.main, c.root, mainRead{ports: mainP, defaults: mainDefaults, envOK: mainEnvOK,
			basePorts: base.Ports, baseDefaults: base.Defaults, baseHad: baseHad, kept: kept, keptOK: keptOK})
	}
	src := envOwn
	// Without following a link: one swapped in after checkOwnEnv would be read and its content written back here.
	env, err := readOwnEnv(envPath)
	if os.IsNotExist(err) && preSrcEnv != nil {
		env, src = preSrcEnv, preSrc
	} else if os.IsNotExist(err) {
		if env, src, err = readCopySource(c); err != nil {
			return nil, nil, err
		}
	} else if err != nil {
		return nil, nil, err
	}

	if k, ok := env.overrideKey(upOverrideKeys); ok {
		return nil, nil, overrideError(command, k, src)
	}
	// A record kept because it changed meanwhile may come from an older read (a check that waited for the lock), so
	// what this run read of the main's .env is avoided as well; it is not recorded.
	used := reg.used(c.root)
	for _, p := range mainP {
		used[p] = true
	}
	for _, p := range kept {
		used[p] = true
	}
	ports, err := allocatePorts(cfg.PortVars, reg.Worktrees[c.root], used, portFree)
	if err != nil {
		return nil, nil, err
	}
	for _, v := range cfg.PortVars {
		env.Set(v.Name, strconv.Itoa(ports[v.Name]))
	}
	proj := c.projectName()
	env.Set("COMPOSE_PROJECT_NAME", proj)
	env.Set("SESSION_COOKIE", sessionCookieName(proj))
	var statefulAdded, statefulWarning string
	if appURL, ok := env.Get("APP_URL"); ok {
		if u, err := url.Parse(appURL); err == nil && u.Hostname() != "" && ports["APP_PORT"] != 0 {
			u.Host = net.JoinHostPort(u.Hostname(), strconv.Itoa(ports["APP_PORT"])) // keeps the brackets of an IPv6 host
			env.Set("APP_URL", u.String())
			statefulAdded, statefulWarning = addStatefulDomain(env, u)
		}
	}
	// The first write: up writes nothing in a directory without Sail. env runs no Sail and does not need it.
	if requireSail {
		if _, err := sailPath(c.root); err != nil {
			return nil, nil, err
		}
	}
	if err := env.Write(envPath); err != nil {
		return nil, nil, err
	}
	switch src {
	case envFromMain, envFromMainExample:
		fmt.Fprintln(stdout, "created .env (copied from the main worktree)")
	case envFromOwnExample:
		fmt.Fprintln(stdout, "created .env (copied from .env.example)")
	}
	previous := reg.Worktrees[c.root]
	reg.Worktrees[c.root] = ports
	if err := reg.save(); err != nil {
		return nil, nil, err
	}
	unlock()
	names := make([]string, 0, len(ports))
	for n := range ports {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		switch p, ok := previous[n]; {
		case !ok || p == ports[n]:
			fmt.Fprintf(stdout, "  %s=%d\n", cell(n), ports[n])
		case !validPort(p):
			fmt.Fprintf(stdout, "  %s=%d (was %d, which is not a valid port)\n", cell(n), ports[n], p)
		default:
			fmt.Fprintf(stdout, "  %s=%d (was %d, which is used elsewhere)\n", cell(n), ports[n], p)
		}
	}
	if statefulAdded != "" {
		fmt.Fprintf(stdout, "  %s: added %s\n", sanctumKey, statefulAdded)
	}
	if statefulWarning != "" {
		fmt.Fprintf(stderr, "warning: %s\n", statefulWarning)
	}
	// Read from what was written, so a port variable appended by Set is seen at the end. Names only, never values:
	// what comes before "=" on a line may be part of a multi-line value.
	if refs := env.refsAbove(cfg.portVarNames()); len(refs) > 0 {
		fmt.Fprintf(stderr, "warning: %s\n", portRefWarning(refs))
	}
	return c, cfg, nil
}

// portRefWarning is the warning about port variables that .env refers to above the line that sets them (#169).
func portRefWarning(names []string) string { return refWarning(".env", names, false) }

// refWarning is portRefWarning for the .env that subject names. A main worktree's .env is the copy source of a new
// worktree's (#171), so its advice says that instead of pointing to a source.
func refWarning(subject string, names []string, main bool) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = cell(n)
	}
	line, its, them := "the line that sets it", "its", "it"
	if len(names) > 1 {
		line, its, them = "the lines that set them", "their", "them"
	}
	tail := ", also in the file this .env was copied from"
	if main {
		tail = " (up and env copy this .env into a new worktree)"
	}
	return fmt.Sprintf("%s refers to %s above %s, where docker compose and Sail do not see %s value "+
		"(they read an empty value or the reference's default), so a client may fall back to its default port, which "+
		"may be another project's service; set %s above every line that refers to %s%s", subject,
		strings.Join(quoted, ", "), line, its, them, them, tail)
}

// mainPorts returns the ports that the main worktree's project directory dir uses for vars: the value in its .env
// when it is a port number, the compose default when .env does not set the variable, sets it empty or does not exist,
// nothing for an invalid value. envOK is false when .env exists but is not a regular file that can be read (a link is
// never followed); found is false when dir is not a directory or not a project directory (isProjectDir: the main
// worktree may lack the project, or have an unrelated directory at that path, and such a main never runs), and then
// nothing is recorded.
func mainPorts(dir string, vars []PortVar) (ports, defaults map[string]int, envOK, found bool) {
	if !isDir(dir) || !isProjectDir(dir) {
		return nil, nil, false, false
	}
	defaults = map[string]int{}
	for _, v := range vars {
		if validPort(v.Default) {
			defaults[v.Name] = v.Default
		}
	}
	env, ok := readMainEnv(dir)
	if !ok {
		return nil, defaults, false, true
	}
	return portsFromEnv(env, defaults), defaults, true, true
}

// mainRead is what a run read of its main worktree's .env before taking the lock (with the rule of mainPorts), and the
// record of that main as it was before the read (basePorts, baseDefaults; baseHad false when there was none).
type mainRead struct {
	ports, defaults, basePorts, baseDefaults map[string]int
	envOK, baseHad                           bool
	inMain                                   bool // check runs in the main worktree (recordMain's inMain); up never does
	// kept holds the ports read for every variable of baseDefaults; keptOK is false when that read failed (or was not
	// made), which is not the same as a variable missing from kept (an invalid value).
	kept   map[string]int
	keptOK bool
}

// recordMainRead records m under the lock by the rule refreshMains follows: the read is applied only while the record is
// still the one it was based on. A record that another run changed meanwhile (or that appeared) is newer and keeps its
// ports and defaults; this relies on recordMain keeping them for ok=false, and worktree is still added. A record that
// is gone (pruned meanwhile) is recorded from the read, which is then all there is to know. A record that is still the
// base also has the variables it keeps for a run that lacks them (see recordMain) refreshed from kept, unless check
// runs in the main worktree, which drops them. It reports whether the record changed.
func (r *Registry) recordMainRead(main, worktree string, m mainRead) bool {
	rec, had := r.Mains[main]
	current := !had || m.baseHad && sameBase(rec, m.basePorts, m.baseDefaults)
	ports, defaults := m.ports, m.defaults
	if had && current && m.envOK && m.keptOK && !m.inMain {
		ports, defaults = maps.Clone(ports), maps.Clone(defaults)
		for name, def := range m.baseDefaults {
			if _, known := m.defaults[name]; known {
				continue
			}
			defaults[name] = def
			if p, ok := m.kept[name]; ok {
				ports[name] = p
			}
		}
	}
	return r.recordMain(main, worktree, ports, defaults, m.envOK && current, m.inMain)
}

// hasOtherKeys reports whether a has a key that b lacks.
func hasOtherKeys(a, b map[string]int) bool {
	for k := range a {
		if _, ok := b[k]; !ok {
			return true
		}
	}
	return false
}

// mainEnvPorts reads the ports of the main worktree's project directory dir for the variables of defaults
// (portsFromEnv), and returns the .env it read (nil when there is none), so that check warns from the same read. ok is
// false when its .env cannot be read. The caller checks dir first.
func mainEnvPorts(dir string, defaults map[string]int) (ports map[string]int, env *envFile, ok bool) {
	env, ok = readMainEnv(dir)
	if !ok {
		return nil, nil, false
	}
	return portsFromEnv(env, defaults), env, true
}

// readMainEnv reads the .env of a main worktree's project directory without following a link. env is nil when there
// is no .env (compose then uses the defaults); ok is false when it exists but cannot be read as a regular file.
func readMainEnv(dir string) (env *envFile, ok bool) {
	envPath := filepath.Join(dir, ".env")
	if _, err := os.Lstat(envPath); os.IsNotExist(err) {
		return nil, true
	} else if err != nil {
		return nil, false
	}
	env, err := readEnvIfRegular(envPath)
	return env, err == nil
}

// portsFromEnv applies the rule of mainPorts to the variables of defaults; env may be nil (no .env). A value is read
// with portValue, so an inline comment is dropped and an empty value counts as absent, as compose's ${VAR:-default}
// does. A default outside 1-65535 (a hand-edited registry) reserves nothing.
func portsFromEnv(env *envFile, defaults map[string]int) map[string]int {
	out := map[string]int{}
	for name, def := range defaults {
		if env != nil {
			if s, ok := env.portValue(name); ok && s != "" {
				if p, ok := parsePort(s); ok {
					out[name] = p
				}
				continue
			}
		}
		if validPort(def) {
			out[name] = def
		}
	}
	return out
}

func warnMainEnv(main string) {
	fmt.Fprintf(stderr, "warning: %s\n", mainEnvUnreadable(main))
}

// mainEnvUnreadable is the warning when mainPorts cannot read the main's .env. A link is not followed here although
// up copies .env through one: only reading ports into the shared registry is held to the read-only commands' rule. The
// cause comes from one Lstat, not from the read that failed (mainPorts reports only ok), so it is "cannot be read" when
// the file changed in between.
func mainEnvUnreadable(main string) string {
	p := filepath.Join(main, ".env")
	cause := "cannot be read"
	if fi, err := os.Lstat(p); err == nil {
		switch {
		case !fi.Mode().IsRegular():
			cause = errEnvNotRegular.Error()
		case fi.Size() > maxSmallFile:
			cause = errEnvTooLarge.Error()
		}
	}
	return fmt.Sprintf("%q %s, so the main worktree's ports are not recorded", p, cause)
}

// envSource is where up took .env from. It is remembered to tailor the guidance in the refusal error.
type envSource int

const (
	envOwn             envSource = iota // the worktree's own .env
	envFromMain                         // the main worktree's .env (copied)
	envFromMainExample                  // the main worktree's .env.example (copied)
	envFromOwnExample                   // the worktree's own .env.example (copied; bare layout only)
)

// readCopySource reads the file a new .env is copied from: in a bare layout the worktree's own .env.example, otherwise
// the main worktree's .env, or its .env.example when there is no .env at all (a dangling link is refused), and only
// when its directory is a project.
func readCopySource(c *ctx) (*envFile, envSource, error) {
	if c.bare { // first: the branches below read c.main, which is empty here
		env, err := readOwnEnvExample(c.root)
		if err != nil {
			return nil, 0, err
		}
		return env, envFromOwnExample, nil
	}
	// The same test as the main's record (mainPorts): Sail sources the copy, so it must come from the project the user
	// expects, never from an unrelated directory at that path. There is no fallback to another source.
	if !isProjectDir(c.main) {
		where := "the main worktree"
		if c.main != c.mainTop {
			where = "the main worktree's directory at the same relative path"
		}
		return nil, 0, fmt.Errorf("cannot copy .env: %s, %q, is not a project directory (no %s, nor %s with a compose "+
			"file; the main worktree may be on a branch without the project); create .env in this worktree first",
			where, c.main, configName, artisanName)
	}
	src := envFromMain
	envPath := filepath.Join(c.main, ".env")
	env, err := readEnv(envPath)
	if os.IsNotExist(err) {
		// readEnv's Stat also says not-exist for a link whose target is missing (a disk not mounted, say); the user
		// meant that target, so .env.example, with its example values, must not silently take its place (#138).
		fi, lerr := os.Lstat(envPath)
		switch {
		case lerr == nil && fi.Mode()&os.ModeSymlink != 0:
			return nil, 0, fmt.Errorf("cannot copy .env: the main worktree's .env, %q, is a symbolic link whose "+
				"target does not exist; fix the link, or create .env in this worktree first", envPath)
		case lerr == nil: // a file put there meanwhile, or (Windows) a junction whose target is missing
			return nil, 0, fmt.Errorf("cannot copy .env: the main worktree's .env, %q, exists but could not be "+
				"opened (it changed meanwhile, or it is a link whose target is missing); create .env in this worktree "+
				"first", envPath)
		case !os.IsNotExist(lerr):
			return nil, 0, fmt.Errorf("cannot copy .env from the main worktree's project directory %q: reading .env "+
				"failed: %w; create .env in this worktree first", c.main, lerr)
		}
		src = envFromMainExample
		env, err = readEnv(filepath.Join(c.main, ".env.example"))
	}
	if err != nil {
		return nil, 0, fmt.Errorf("cannot copy .env from the main worktree's project directory %q: reading .env (or "+
			".env.example when there is no .env) failed: %w; create .env in this worktree first", c.main, err)
	}
	return env, src, nil
}

// readOwnEnvExample reads .env.example of the project directory root, the source of .env in a bare layout. Unlike the
// main worktree's files, it comes from the branch checked out here, so only a regular file is read: a link committed
// on a branch must not copy a file from elsewhere on the host into a .env that Sail sources.
func readOwnEnvExample(root string) (*envFile, error) {
	p := filepath.Join(root, ".env.example")
	if _, err := os.Lstat(p); os.IsNotExist(err) {
		return nil, fmt.Errorf("the repository is bare, so there is no main worktree to copy .env from, and %q does not exist; create .env first", p)
	} else if err != nil {
		return nil, err
	}
	env, err := readEnvIfRegular(p)
	if err != nil {
		return nil, fmt.Errorf("cannot copy .env: %w; create .env first", err)
	}
	return env, nil
}

func upOverrideError(key string, src envSource) error { return overrideError("up", key, src) }

// overrideError refuses an override key in .env or its copy source for command (up or env, a fixed name).
func overrideError(command, key string, src envSource) error {
	switch src {
	case envOwn:
		return fmt.Errorf(".env has %[2]s, so %[1]s cannot continue (it could point at another compose file); remove that line from .env", command, key)
	case envFromMain:
		return fmt.Errorf("the main worktree's .env has %[2]s, which would be copied into this .env, so %[1]s cannot continue (it could point at another compose file). "+
			"Remove it from the main .env (this also affects the source of other worktrees), or create .env in this worktree first without that line and run %[1]s again", command, key)
	case envFromMainExample:
		return fmt.Errorf("the main worktree's .env.example has %[2]s, which would be copied into this .env, so %[1]s cannot continue (it could point at another compose file). "+
			"Remove it from .env.example, or create .env in this worktree first without that line and run %[1]s again", command, key)
	case envFromOwnExample:
		return fmt.Errorf(".env.example has %[2]s, which would be copied into this .env, so %[1]s cannot continue (it could point at another compose file). "+
			"Remove it from .env.example, or create .env in this worktree first without that line and run %[1]s again", command, key)
	}
	return fmt.Errorf("unknown .env source: %d", src)
}

func cmdStop(args []string) error {
	if err := nativeWindowsError("stop"); err != nil {
		return err
	}
	c, err := loadCtx()
	if err != nil {
		return err
	}
	cfg, err := c.teardownConfig()
	if err != nil {
		return err
	}
	// stop never writes .env and stopping can be undone, so it does not refuse like up and rm do.
	// It only warns when it may stop another project.
	if !c.isMain() {
		warnStopTarget(c)
	}
	return runSail(c.root, cfg, append([]string{"stop"}, args...))
}

// stdin, stdout and stderr are the input of the confirmation prompt, up's report and warnings (replaced by tests).
var (
	stdin  io.Reader = os.Stdin
	stdout io.Writer = os.Stdout
	stderr io.Writer = os.Stderr
)

// safeProjectName is a name that may be embedded in a recovery command. Values in .env are untrusted, so only
// characters that the shell cannot interpret are allowed, with an alphanumeric first one so that docker does not take
// the name for an option. The length limit only bounds what is printed. It leaves room above the longest name
// projectName makes, 255 + "-" + 255 + "-" + 6 hex digits = 518 bytes (base names of at most 255 bytes; non-ASCII runs
// become one "-"), so every legitimate name gets the hint.
var safeProjectName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,599}$`)

// nameMismatchError is the error when rm refuses. The first line gives the main remedy (set .env back to the
// worktree's own name). The name in .env (got) is untrusted, so it is shown with %+q and only a got made of safe
// characters is embedded in the recovery command. The worktree's name (want) is built from safe characters by
// projectName, but it is displayed through the same check just in case. On native Windows the message is
// windowsMismatchMessage instead.
func nameMismatchError(got, want string) error {
	shown := fmt.Sprintf("%+q", want)
	if safeProjectName.MatchString(want) {
		shown = want // without quotes (can be written to .env as is)
	}
	if nativeWindows {
		return fmt.Errorf("%s", windowsMismatchMessage(got, shown))
	}
	msg := fmt.Sprintf("set COMPOSE_PROJECT_NAME in .env to %s and run rm again (the current %+q does not match this worktree's name, so rm refuses).", shown, got)
	if safeProjectName.MatchString(got) {
		msg += fmt.Sprintf("\nOnly to remove a project that an older version created under a different name, do the following in order."+
			"\n  1. Run `docker compose ls -a` and confirm that %s belongs to this worktree and not to another worktree or project."+
			"\n  2. COMPOSE_* variables in your shell change the target: check with `env | grep '^COMPOSE_'` and unset every variable shown."+
			"\n  3. Run the following (-v also removes volumes, i.e. database data, and cannot be undone):"+
			"\n      docker compose -p %s down -v --rmi local --remove-orphans", got, got)
	} else {
		msg += "\nThe name in .env is not made only of lowercase letters, digits, _ and - (capitals etc. may differ from the name compose uses), so no manual removal command is shown. Check the target with `docker compose ls -a`."
	}
	return fmt.Errorf("%s", msg)
}

// windowsMismatchMessage is nameMismatchError on native Windows (#140). There up is refused, and a name in .env that
// does not match is most likely the one up wrote inside WSL2, which sees the worktree under another path: its project
// runs on the same Docker daemon, so neither "set the name and run rm again" nor the manual down -v command of older
// versions is offered, as either would remove the volumes WSL2 uses.
func windowsMismatchMessage(got, shown string) string {
	return fmt.Sprintf("the current COMPOSE_PROJECT_NAME %+q in .env does not match this worktree's name on Windows, %s, "+
		"so rm refuses.", got, shown) +
		"\nIf up ran inside WSL2, .env has the name WSL2 uses (it sees this worktree under another path): run rm " +
		"inside WSL2, which also releases the ports in its own registry." +
		"\nA port record that an older version wrote here on Windows (before up stopped running on native Windows) " +
		"is released by `sail-worktree rm --registry-only`, which runs no docker." +
		"\nDo not change COMPOSE_PROJECT_NAME to make rm run here: rm also runs `docker compose down -v` for the " +
		"name in .env, which removes that project's volumes (database data) and cannot be undone."
}

// warnStopTarget warns before stop when .env seems to point at another compose file or project.
// It is best effort and cannot detect overrides by shell expressions. It reads .env only if it is a regular file of at
// most 1 MiB, and says so when it could not check one that exists.
func warnStopTarget(c *ctx) {
	env, err := readEnvIfRegular(filepath.Join(c.root, ".env"))
	if os.IsNotExist(err) {
		return
	} else if err != nil {
		fmt.Fprintf(stderr, "warning: .env was not checked for settings that make stop stop another project: %s\n", escapeControl(err.Error()))
		return
	}
	if k, ok := env.overrideKey(upOverrideKeys); ok {
		fmt.Fprintf(stderr, "warning: .env has %s, so stop may stop a compose project other than this worktree's\n", k)
	}
	if name, ok := env.Get("COMPOSE_PROJECT_NAME"); ok {
		if want := c.projectName(); name != want {
			fmt.Fprintf(stderr, "warning: COMPOSE_PROJECT_NAME in .env (%+q) differs from this worktree's name (%+q); stop may stop another project\n", name, want)
		}
	}
}

// parseYes reads the arguments of rm (through parseRmArgs) and prune: -y or --yes skips the confirmation, and any
// other argument is refused.
func parseYes(args []string) (bool, error) {
	yes := false
	for _, a := range args {
		if a != "-y" && a != "--yes" {
			return false, fmt.Errorf("unknown argument: %s", a)
		}
		yes = true
	}
	return yes, nil
}

// confirm prints prompt to stdout and reports whether the answer read from stdin is y or yes. Anything else, an empty
// input included, prints "aborted" itself, so the default is no. prompt is printed as is: quote untrusted values in it.
func confirm(prompt string) bool {
	fmt.Fprint(stdout, prompt)
	ans, _ := bufio.NewReader(stdin).ReadString('\n')
	if a := strings.ToLower(strings.TrimSpace(ans)); a == "y" || a == "yes" {
		return true
	}
	fmt.Fprintln(stdout, "aborted")
	return false
}

// parseRmArgs reads rm's arguments: --registry-only, and -y as parseYes reads it.
func parseRmArgs(args []string) (yes, registryOnly bool, err error) {
	rest := make([]string, 0, len(args))
	for _, a := range args {
		if a == "--registry-only" {
			registryOnly = true
			continue
		}
		rest = append(rest, a)
	}
	yes, err = parseYes(rest)
	return yes, registryOnly, err
}

func cmdRm(args []string) error {
	yes, registryOnly, err := parseRmArgs(args)
	if err != nil {
		return err
	}
	if registryOnly {
		return rmRegistryOnly(yes)
	}
	c, err := loadCtx()
	if err != nil {
		return err
	}
	if c.isMain() {
		return fmt.Errorf("cannot run in the main worktree")
	}
	cfg, err := c.teardownConfig()
	if err != nil {
		return err
	}
	envPath := filepath.Join(c.root, ".env")
	if err := checkOwnEnv(envPath); err != nil {
		return err
	}
	env, err := readOwnEnv(envPath)
	if os.IsNotExist(err) {
		if nativeWindows { // up is refused here, so do not point to it (#140)
			return fmt.Errorf("cannot read .env (up does not run on native Windows, and up inside WSL2 writes this "+
				"same .env, so most likely there is no project here for rm to remove; a port record that an older version wrote "+
				"here is released by `sail-worktree rm --registry-only`, which runs no docker): %w", err)
		}
		return fmt.Errorf("cannot read .env (run this in a worktree where up has been run): %w", err)
	} else if err != nil {
		return fmt.Errorf("cannot read .env: %w", err)
	}
	if k, ok := env.overrideKey(rmOverrideKeys); ok {
		return fmt.Errorf(".env has %s, so rm cannot continue (it could point at another compose file or set of services); remove that line from .env before rm", k)
	}
	proj, ok := env.Get("COMPOSE_PROJECT_NAME")
	if !ok || proj == "" {
		return fmt.Errorf("COMPOSE_PROJECT_NAME is missing in .env")
	}
	// down -v cannot be undone, so do not trust the value in .env: recompute this worktree's name and require an exact
	// match (this refuses a leftover name of another project or worktree, a hand-edited name, or a moved worktree).
	if want := c.projectName(); proj != want {
		return nameMismatchError(proj, want)
	}
	// Do every refusing check before the confirmation prompt (never refuse after the user answered y).
	// -f gets the checked real path, not the configured one, so docker does not resolve the links again.
	composePath, err := composeInsideProject(c.root, cfg.Compose)
	if err != nil {
		return err
	}
	// This read detects a broken registry before anything is removed, and finds the alias keys to release, so that only
	// they are resolved under the lock (it never refuses). The registry is read again after docker for the release. Do
	// not remove it.
	pre, err := loadRegistry()
	if err != nil {
		return err
	}
	aliases := pre.aliasesOf(c.root, c.main)
	if !yes && !confirm(fmt.Sprintf("This removes the containers, networks, volumes (including database data) "+
		"and built images of project %q. Continue? [y/N] ", proj)) {
		return nil
	}
	// Pass the project name, directory and compose file explicitly, and run without COMPOSE_* and the port variables
	// from the environment, as stop does through runSail (shell values take precedence over .env when compose expands
	// the file).
	if err := runner(c.root, cleanEnv(cfg.portVarNames()), "docker", rmArgs(proj, c.root, composePath)...); err != nil {
		return err
	}
	// Read the registry again after docker so that an update by another up during the removal is not lost. The lock is
	// taken only now, never while docker runs.
	unlock, err := lockRegistry()
	if err != nil {
		return fmt.Errorf("docker finished removing, but the registry could not be locked, so the port assignments "+
			"are not released (run rm again): %w", err)
	}
	defer unlock()
	reg, err := loadRegistry()
	if err != nil {
		return fmt.Errorf("docker finished removing, but the port assignments cannot be read: %w", err)
	}
	reg.migrateAliases(c.root, c.main, aliases)
	c.release(reg)
	if err := reg.save(); err != nil {
		return err
	}
	unlock()
	fmt.Fprintln(stdout, "released the port assignments")
	return nil
}

// release removes this worktree's record from reg: its key and its entry in the main worktree's list. The caller has
// folded the alias keys into root with migrateAliases.
func (c *ctx) release(reg *Registry) {
	delete(reg.Worktrees, c.root)
	if !c.bare { // a bare layout records no main worktree
		reg.forgetWorktree(c.main, c.root)
	}
}

// heldRecord folds the alias keys found before into root (in reg's memory only) and returns root's ports, whether it
// has a key, and whether release would change reg (a key or an entry in the main worktree's list).
func (c *ctx) heldRecord(reg *Registry, aliases []string) (ports map[string]int, keyed, changes bool) {
	reg.migrateAliases(c.root, c.main, aliases)
	ports, keyed = reg.Worktrees[c.root]
	return ports, keyed, keyed || (!c.bare && slices.Contains(reg.Mains[c.main].Worktrees, c.root))
}

// rmRegistryOnly is rm --registry-only (#149): it releases this worktree's registry record without down -v, for a record
// whose .env holds another name (on native Windows, the one up wrote inside WSL2). It reads neither .env nor the
// configuration and runs no docker, so the guards of down -v do not apply; the main worktree is still refused.
func rmRegistryOnly(yes bool) error {
	c, err := loadCtx()
	if err != nil {
		return err
	}
	if c.isMain() {
		return fmt.Errorf("cannot run in the main worktree")
	}
	pre, err := loadRegistry()
	if err != nil {
		return err
	}
	aliases := pre.aliasesOf(c.root, c.main)
	shown, keyed, changes := c.heldRecord(pre, aliases)
	if !changes {
		fmt.Fprintf(stdout, "no registry record of %q to release\n", c.root)
		return nil
	}
	fmt.Fprintf(stdout, "This releases only the registry record of worktree %q (ports: %s).\n", c.root,
		cell(portsCell(shown)))
	fmt.Fprintln(stdout, "Its containers, networks, volumes and built images are not touched "+
		"(`docker compose ls -a` lists them).")
	if !yes && !confirm("Release the record? [y/N] ") {
		return nil
	}
	unlock, err := lockRegistry()
	if err != nil {
		return fmt.Errorf("the registry could not be locked, so nothing was released (run rm --registry-only again): %w", err)
	}
	defer unlock()
	reg, err := loadRegistry()
	if err != nil {
		return err
	}
	ports, keyedNow, changesNow := c.heldRecord(reg, aliases)
	if !changesNow {
		fmt.Fprintf(stdout, "no registry record of %q to release\n", c.root)
		return nil
	}
	// Release only what the user confirmed, as prune does: an up that recorded other ports meanwhile wins.
	if keyedNow != keyed || !maps.Equal(ports, shown) {
		return fmt.Errorf("the registry record of %q changed after the prompt, so nothing was released (run rm "+
			"--registry-only again)", c.root)
	}
	c.release(reg)
	if err := reg.save(); err != nil {
		return err
	}
	unlock()
	fmt.Fprintf(stdout, "released the registry record of %q (containers, networks and volumes were not touched)\n", c.root)
	return nil
}

// rmArgs are the arguments rm passes to docker. The project name, directory and compose file are all explicit.
func rmArgs(proj, root, composePath string) []string {
	return []string{"compose", "--project-name", proj, "--project-directory", root,
		"-f", composePath, "down", "-v", "--rmi", "local", "--remove-orphans"}
}

// sailPath returns vendor/bin/sail of the project, or an error when it is missing.
func sailPath(root string) (string, error) {
	sail := filepath.Join(root, "vendor", "bin", "sail")
	if _, err := os.Stat(sail); err != nil {
		return "", fmt.Errorf("%s not found; run `composer install`", sail)
	}
	return sail, nil
}

func runSail(root string, cfg *Config, args []string) error {
	sail, err := sailPath(root)
	if err != nil {
		return err
	}
	// Shell variables take precedence over .env, so drop the port variables to keep them in line with the assigned ports.
	return runner(root, cleanEnv(cfg.portVarNames()), sail, args...)
}

// portVarNames lists the names of the port variables, for cleanEnv to drop. stop (through runSail) and rm share it, so
// that sail and docker run without the same names.
func (c *Config) portVarNames() []string {
	names := make([]string, 0, len(c.PortVars))
	for _, v := range c.PortVars {
		names = append(names, v.Name)
	}
	return names
}

// cleanEnv returns the current environment without every variable that starts with COMPOSE_, SAIL_FILES and the
// variables in drop (they can point at another compose file or project). DOCKER_HOST, the proxy variables,
// SSH_AUTH_SOCK etc. are kept because users set them on purpose (reservedNames keeps them from being port variables,
// which drop would remove). This removes environment variables; it is separate from upOverrideKeys and
// rmOverrideKeys, which refuse keys in .env.
func cleanEnv(drop []string) []string { return filterEnv(os.Environ(), drop) }

// filterEnv removes cleanEnv's targets from environ. Names are compared case-insensitively (Windows environment
// variable names are; dropping a lowercase compose_ on unix too is on the safe side). The result is never nil, even
// when everything is removed: a nil Env makes exec.Cmd inherit the whole parent environment. Variables with an empty
// name such as Windows' "=C:=C:\..." are kept.
func filterEnv(environ, drop []string) []string {
	dropped := dropsEnv(drop)
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		if k, _, _ := strings.Cut(kv, "="); !dropped(k) {
			out = append(out, kv)
		}
	}
	return out
}

// droppedNames lists, sorted and once each, the names in environ that filterEnv would remove for drop, as environ
// spells them.
func droppedNames(environ, drop []string) []string {
	dropped := dropsEnv(drop)
	var names []string
	for _, kv := range environ {
		if k, _, _ := strings.Cut(kv, "="); dropped(k) && !slices.Contains(names, k) {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	return names
}

// dropsEnv reports which environment variable names filterEnv removes: SAIL_FILES, every COMPOSE_* and the names of
// drop, compared case-insensitively.
func dropsEnv(drop []string) func(name string) bool {
	skip := map[string]bool{"SAIL_FILES": true}
	for _, k := range drop {
		skip[strings.ToUpper(k)] = true
	}
	return func(name string) bool {
		k := strings.ToUpper(name)
		return skip[k] || strings.HasPrefix(k, "COMPOSE_")
	}
}

func runCmdEnv(dir string, env []string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// output runs a read-only query for docker (tests replace it). git is queried through runOutput directly, so a test
// that fakes docker still gets real git answers.
var output = runOutput

// maxOutput caps what runOutput keeps from a child process.
const maxOutput = 1 << 20

// runOutput runs name with an explicit environment (never nil, so the parent environment is not inherited), no stdin
// (a prompt cannot block it), stderr discarded, a timeout, and stdout capped at maxOutput while it is read: more than
// that is an error. A missing binary, a timeout and a non-zero exit are errors the callers degrade on.
func runOutput(dir string, env []string, timeout time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	if env == nil {
		env = []string{}
	}
	cmd.Env = env
	cmd.WaitDelay = 2 * time.Second
	w := &cappedBuffer{max: maxOutput}
	cmd.Stdout = w
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	if w.over {
		return nil, fmt.Errorf("%s: output is larger than %d bytes", name, maxOutput)
	}
	return w.buf.Bytes(), nil
}

// cappedBuffer keeps at most max bytes and drops the rest (the child keeps running to the end, so it never gets
// SIGPIPE); over records that something was dropped.
type cappedBuffer struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); len(p) > room {
		c.buf.Write(p[:room])
		c.over = true
		return len(p), nil
	}
	return c.buf.Write(p)
}
