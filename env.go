package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// composePortRe matches a host-side port mapping such as '${APP_PORT:-80}:80'. The ":" after "}" keeps environment
// entries (- DB_PORT=${DB_PORT:-3306}) out, since up rewrites every variable it detects.
var composePortRe = regexp.MustCompile(`\$\{([A-Z][A-Z0-9_]*PORT):-(\d+)\}:`)

// PortVar is a port environment variable detected in compose.yml.
type PortVar struct {
	Name    string `json:"name"`
	Default int    `json:"default"`
}

// detectPortVars detects the port variables, in order of appearance, from the ports entries
// of compose.yml (e.g. - '${APP_PORT:-80}:80'). A default that is not a port number (0, above 65535) is dropped.
func detectPortVars(composeYAML string) []PortVar {
	var vars []PortVar
	seen := map[string]bool{}
	for _, line := range strings.Split(composeYAML, "\n") {
		t := strings.TrimSpace(line)
		if !strings.HasPrefix(t, "-") || strings.HasPrefix(t, "#") {
			continue
		}
		for _, m := range composePortRe.FindAllStringSubmatch(t, -1) {
			if seen[m[1]] {
				continue
			}
			d, err := strconv.Atoi(m[2])
			if err != nil || !validPort(d) {
				continue
			}
			seen[m[1]] = true
			vars = append(vars, PortVar{Name: m[1], Default: d})
		}
	}
	return vars
}

// envFile is a .env file that can be read and written as KEY=VALUE while keeping its line structure.
type envFile struct {
	lines []string
}

// The refusals of the .env reads (except readEnv's "not a regular file") wrap these after the quoted path. Each text is
// the cause, so that a message built without the read's error (mainEnvUnreadable) names it in the same words.
var (
	errEnvTooLarge   = errors.New("is larger than 1 MiB")
	errEnvNotRegular = errors.New("is a symbolic link or not a regular file")
	errEnvHardLinked = errors.New("is hard-linked to another file")
)

// readEnv reads path through a link: the source a new .env is copied from (up copies the main worktree's .env through a
// link). Like every .env read it refuses a file larger than maxSmallFile rather than cut it. It opens only a regular
// file (openRegular, so a FIFO does not block up and a device is not opened); the refusal says "is not a regular
// file", as readSmallFile does, since errEnvNotRegular would name a link, which is followed here. A missing file
// returns the Stat error unwrapped for readCopySource's os.IsNotExist.
func readEnv(path string) (*envFile, error) {
	f, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseEnvFile(f, path)
}

// parseEnvFile reads at most maxSmallFile bytes of f: a cut could drop a port variable silently, so a larger file is
// refused.
func parseEnvFile(f *os.File, path string) (*envFile, error) {
	b, err := io.ReadAll(io.LimitReader(f, maxSmallFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxSmallFile {
		return nil, fmt.Errorf("%q %w", path, errEnvTooLarge)
	}
	return parseEnv(bytes.NewReader(b))
}

// readEnvIfRegular reads path only if it is a regular file: stop's warning, status, the main worktree's .env for the
// mains record (up and check, through readMainEnv) and the .env.example a bare layout copies. A missing file returns
// the error of Lstat unwrapped (os.IsNotExist); links, FIFOs and devices are refused with errEnvNotRegular, a file
// larger than maxSmallFile with errEnvTooLarge.
func readEnvIfRegular(path string) (*envFile, error) {
	return readRegularEnv(path, false)
}

// readOwnEnv reads the worktree's own .env, which up and rm write, by the rule of checkOwnEnv: so that a link swapped in
// after checkOwnEnv is not read either, it is also refused at the read, and so is (on Unix) a file with other hard
// links. Errors are those of readEnvIfRegular.
func readOwnEnv(path string) (*envFile, error) {
	return readRegularEnv(path, true)
}

// readRegularEnv reads path for readEnvIfRegular and readOwnEnv. So that open does not block even if the path is
// swapped for a FIFO between Lstat and open, it opens with O_NONBLOCK (which does not affect reading a regular file)
// and Stats the opened fd again; O_NOCTTY keeps a terminal swapped in from becoming the controlling one (#131). On Unix
// a link swapped in after the Lstat fails the open with ELOOP (O_NOFOLLOW), which is refused like one the Lstat saw; on
// Windows the Lstat is the only link check, as in writeFileNoFollow.
func readRegularEnv(path string, refuseHardLink bool) (*envFile, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%q %w", path, errEnvNotRegular)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|openNonBlock|openNoFollow|openNoCTTY, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, fmt.Errorf("%q %w", path, errEnvNotRegular)
	} else if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err = f.Stat(); err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%q %w", path, errEnvNotRegular)
	}
	if refuseHardLink && hasMultipleLinks(fi) {
		return nil, fmt.Errorf("%q %w", path, errEnvHardLinked)
	}
	return parseEnvFile(f, path)
}

func parseEnv(r io.Reader) (*envFile, error) {
	e := &envFile{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		e.lines = append(e.lines, sc.Text())
	}
	return e, sc.Err()
}

func keyOf(line string) (string, bool) {
	t := strings.TrimSpace(line)
	if t == "" || strings.HasPrefix(t, "#") {
		return "", false
	}
	if rest, ok := strings.CutPrefix(t, "export"); ok && rest != "" && (rest[0] == ' ' || rest[0] == '\t') {
		t = strings.TrimSpace(rest)
	}
	k, _, ok := strings.Cut(t, "=")
	if !ok {
		return "", false
	}
	return strings.TrimSpace(k), true
}

// Raw returns the text after "=" on the first line of key, as written.
func (e *envFile) Raw(key string) (string, bool) {
	for _, l := range e.lines {
		if k, ok := keyOf(l); ok && k == key {
			_, v, _ := strings.Cut(l, "=")
			return v, true
		}
	}
	return "", false
}

// lastRaw is Raw for the last line of key.
func (e *envFile) lastRaw(key string) (string, bool) {
	for i := len(e.lines) - 1; i >= 0; i-- {
		if k, ok := keyOf(e.lines[i]); ok && k == key {
			_, v, _ := strings.Cut(e.lines[i], "=")
			return v, true
		}
	}
	return "", false
}

// duplicateKeys returns, sorted, the names that keyOf finds on more than one line, as lastRaw and portValue see keys.
// Like them it reads line by line: a line inside a multi-line quoted value that looks like KEY=... counts as a line of
// that key. Only this warning could skip such lines, which would make it disagree with the port portValue reads, and
// making every reader quote-aware would let one unclosed quote hide every later key from Set.
func (e *envFile) duplicateKeys(names []string) []string {
	count := map[string]int{}
	for _, l := range e.lines {
		if k, ok := keyOf(l); ok {
			count[k]++
		}
	}
	var out []string
	for _, n := range slices.Sorted(slices.Values(names)) {
		if count[n] > 1 {
			out = append(out, n)
		}
	}
	return out
}

// envRefRe matches a variable reference: $NAME, or ${NAME followed by "}" or an operator (${NAME:-x}, ${NAME-x}, ...).
// The name is greedy, so $APP_PORTX is not APP_PORT.
var envRefRe = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)`)

// refsAbove returns, in the order of names, the names that a line refers to above the first line of the name (the one
// Set leaves), or anywhere when no line sets it: there compose and Sail's bash see an empty value or the default. Of
// an assignment only the value is read, and none that starts with a single quote (as portValue reads it), which no
// loader expands. Lines are read one by one, as in duplicateKeys; AGENTS.md lists what that and escapes miss or add.
func (e *envFile) refsAbove(names []string) []string {
	def := map[string]int{}
	for _, n := range names {
		def[n] = len(e.lines) // no line sets it: every reference is above
	}
	for i := len(e.lines) - 1; i >= 0; i-- {
		if k, ok := keyOf(e.lines[i]); ok {
			if _, want := def[k]; want {
				def[k] = i
			}
		}
	}
	found := map[string]bool{}
	for i, l := range e.lines {
		if t := strings.TrimSpace(l); t == "" || t[0] == '#' {
			continue
		}
		text := l
		if _, ok := keyOf(l); ok {
			_, text, _ = strings.Cut(l, "=")
			if v := strings.TrimLeft(text, " \t"); v != "" && v[0] == '\'' {
				continue
			}
		}
		for _, m := range envRefRe.FindAllStringSubmatch(text, -1) {
			if d, want := def[m[1]]; want && i < d {
				found[m[1]] = true
			}
		}
	}
	var out []string
	for _, n := range names {
		if found[n] {
			out = append(out, n)
		}
	}
	return out
}

func (e *envFile) Get(key string) (string, bool) {
	v, ok := e.Raw(key)
	return strings.Trim(strings.TrimSpace(v), `"'`), ok
}

// portValue reads a main worktree's port as compose and Sail's bash read it: a quoted value ends at its closing quote,
// and an unquoted one at a "#" that follows a space or tab; spaces around it are dropped. An empty result means the
// compose default applies, like an absent key. Where the two read a form differently, the result is the value one of
// them uses ('3307'#x, and "= 3307", which bash does not assign) or not a port ("33"07), which reserves nothing, as
// before. Unlike Get it reads the last line of key: Sail sources .env, so the last assignment wins, and compose keeps
// the last value too. A last line that bash does not assign ("KEY =3307") is read all the same. It does not expand
// variables.
// Only the main's ports use it; Get keeps comments because up writes what it returns back to .env (APP_URL).
func (e *envFile) portValue(key string) (string, bool) {
	raw, ok := e.lastRaw(key)
	if !ok {
		return "", false
	}
	if v := strings.TrimLeft(raw, " \t"); v != "" && (v[0] == '"' || v[0] == '\'') {
		end := strings.IndexByte(v[1:], v[0])
		if end < 0 {
			return v, true // no closing quote: not a port
		}
		// After the quote only a comment may follow; bash joins other text to the value.
		if rest := strings.TrimLeft(v[2+end:], " \t"); rest != "" && rest[0] != '#' {
			return v, true
		}
		return v[1 : 1+end], true
	}
	// raw starts right after "=", so a "#" there is part of the value, as in bash.
	for i := 1; i < len(raw); i++ {
		if raw[i] == '#' && (raw[i-1] == ' ' || raw[i-1] == '\t') {
			raw = raw[:i]
			break
		}
	}
	return strings.Trim(raw, " \t"), true
}

// Set replaces the first line of the key and removes later duplicates (Sail uses the last value and Laravel's
// Dotenv the first, so leftover duplicates would make them disagree). If the key is missing it is appended.
func (e *envFile) Set(key, value string) {
	out := e.lines[:0:0]
	found := false
	for _, l := range e.lines {
		if k, ok := keyOf(l); ok && k == key {
			if found {
				continue
			}
			found = true
			l = key + "=" + value
		}
		out = append(out, l)
	}
	if !found {
		out = append(out, key+"="+value)
	}
	e.lines = out
}

// Write writes the .env file, after checkOwnEnv. A new file is created with mode 0600 (it holds APP_KEY and
// DB_PASSWORD); the mode of an existing file is left unchanged.
func (e *envFile) Write(path string) error {
	if err := checkOwnEnv(path); err != nil {
		return err
	}
	s := strings.Join(e.lines, "\n")
	if !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	return writeFileNoFollow(path, []byte(s), 0o600)
}

// errNotOwnFile is wrapped by the refusals writeFileNoFollow's checks make, so that callers can tell them from I/O
// errors (on Unix a link swapped in after the Lstat still fails, with the plain error of O_NOFOLLOW).
var errNotOwnFile = errors.New("refusing to write to it")

// writeFileNoFollow writes data to path without following a link to another file: a symbolic link, a non-regular
// file and (on Unix) a file with other hard links are refused. A new file gets perm; an existing one keeps its mode.
// The Lstat is the only link check on Windows, where openNoFollow is 0.
func writeFileNoFollow(path string, data []byte, perm os.FileMode) error {
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			return fmt.Errorf("%q is a symbolic link or not a regular file: %w", path, errNotOwnFile)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	// O_TRUNC would truncate before the check, so check after opening and then Truncate.
	// O_NOFOLLOW (unix) refuses a symlink even if the path is swapped for one after the Lstat, O_NONBLOCK keeps a
	// FIFO swapped in from blocking the open, and O_NOCTTY keeps a terminal swapped in from becoming the controlling
	// one (#131).
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|openNoFollow|openNonBlock|openNoCTTY, perm)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err == nil && (!fi.Mode().IsRegular() || hasMultipleLinks(fi)) {
		err = fmt.Errorf("%q is not a regular file or is hard-linked to another file: %w", path, errNotOwnFile)
	}
	if err == nil {
		err = f.Truncate(0)
	}
	if err == nil {
		_, err = f.Write(data)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// checkOwnEnv checks that the worktree's own .env may be read and written.
// It refuses a symbolic link (which would rewrite the target, e.g. the main worktree's .env) and a hard link.
// A missing file is fine (it will be created).
func checkOwnEnv(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symbolic link; replace it with a real file so that the link target is not rewritten", path)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	if hasMultipleLinks(fi) {
		return fmt.Errorf("%s is hard-linked to another file; replace it with a real file so that the other file (e.g. the main worktree's .env) is not rewritten", path)
	}
	return nil
}

// Keys that, when set in .env, can point at another compose file or project. The commands refuse different sets
// (COMPOSE_* in the process environment are all removed by cleanEnv, which is a separate mechanism).
var (
	// Keys up refuses: with them compose would not read the ports and project name up writes to .env, or would use
	// another compose file. COMPOSE_PROFILES is allowed: it only starts more services and does not point elsewhere.
	upOverrideKeys = []string{"COMPOSE_FILE", "COMPOSE_ENV_FILES", "SAIL_FILES"}
	// Keys rm refuses: rm cannot be undone, so it also refuses COMPOSE_PROFILES, which can change the set of services.
	rmOverrideKeys = append(append([]string{}, upOverrideKeys...), "COMPOSE_PROFILES")
)

// overrideKey returns the first of keys that is set in .env.
func (e *envFile) overrideKey(keys []string) (string, bool) {
	for _, k := range keys {
		if _, ok := e.Get(k); ok {
			return k, true
		}
	}
	return "", false
}
