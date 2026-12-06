package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// maxIndentWidth caps an indent width taken from .editorconfig or an existing file.
const maxIndentWidth = 16

// editorconfigIndent returns the indentation that the .editorconfig files from root up to wtTop give the file name in
// root, or "" when they give none. Both are real paths and root is inside wtTop, so the walk never leaves the
// worktree. Files are read with readSmallFile (links followed, regular files only, 1 MiB); a missing one is skipped,
// and any other error is returned, since the file not read may have held root = true or the deciding section.
func editorconfigIndent(wtTop, root, name string) (string, error) {
	var files []ecFile // closest first
	for dir := root; ; {
		path := filepath.Join(dir, ".editorconfig")
		b, err := readSmallFile(path)
		if os.IsNotExist(err) {
			// A dangling link is not "no file": what it was meant to say is unknown.
			if _, lerr := os.Lstat(path); lerr == nil {
				return "", fmt.Errorf("%q is a link to a missing file", path)
			}
		} else if err != nil {
			return "", err
		} else {
			f := parseEditorconfig(string(b))
			f.dir = dir
			files = append(files, f)
			if f.root {
				break
			}
		}
		// The string compare stops at wtTop; within stops the walk too if git and realPath spell it differently.
		parent := filepath.Dir(dir)
		if dir == wtTop || parent == dir || !within(wtTop, parent) {
			break
		}
		dir = parent
	}
	var p indentProps
	target := filepath.Join(root, name)
	for i := len(files) - 1; i >= 0; i-- {
		rel, err := filepath.Rel(files[i].dir, target)
		if err != nil {
			continue
		}
		rel = filepath.ToSlash(rel)
		for _, s := range files[i].sections {
			if s.glob != nil && s.glob.MatchString(rel) {
				for _, kv := range s.props {
					p.set(kv[0], kv[1])
				}
			}
		}
	}
	return p.indent(), nil
}

type ecFile struct {
	dir      string
	root     bool
	sections []ecSection
}

type ecSection struct {
	glob  *regexp.Regexp // nil: a glob outside the supported subset, which matches nothing
	props [][2]string    // lower-cased key and value, in file order
}

// parseEditorconfig reads the INI form of the EditorConfig spec. It never fails: a line it cannot read is ignored.
// There are no inline comments (the current spec), so "indent_size = 4 # x" is an invalid value.
func parseEditorconfig(s string) ecFile {
	var f ecFile
	s = strings.TrimPrefix(s, "\uFEFF")
	var cur *ecSection
	for _, line := range strings.Split(s, "\n") {
		line = strings.Trim(line, " \t\r")
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' {
			if len(line) >= 2 && line[len(line)-1] == ']' {
				f.sections = append(f.sections, ecSection{glob: compileGlob(line[1 : len(line)-1])})
				cur = &f.sections[len(f.sections)-1]
			}
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.ToLower(strings.TrimSpace(v))
		if cur == nil {
			if k == "root" && v == "true" {
				f.root = true
			}
			continue
		}
		cur.props = append(cur.props, [2]string{k, v})
	}
	return f
}

// compileGlob turns a section name into an anchored regexp matched against the slash-separated path relative to the
// .editorconfig's directory, or nil when the name is outside the supported subset: literals, *, **, ?, and a brace
// list {a,b} of two or more alternatives without nesting. Brace lists and ** are kept for the usual [*.{json,yml}] and
// [**.json] forms. Character classes, {n1..n2} ranges, nested braces, {single} (a literal in the spec), backslash
// escapes and an empty name are not read. A name without / matches the base name at any depth; with one, it is
// relative to the directory (a leading / dropped), and a /**/ also matches a single /.
func compileGlob(g string) *regexp.Regexp {
	if g == "" {
		return nil
	}
	var re strings.Builder
	if strings.Contains(g, "/") {
		g = strings.TrimPrefix(g, "/")
		re.WriteString("^")
	} else {
		re.WriteString("^(?:.*/)?")
	}
	inBrace, alts := false, 0
	for i := 0; i < len(g); i++ {
		c := g[i]
		switch {
		case c == '*' && i+1 < len(g) && g[i+1] == '*':
			i++
			if i+1 < len(g) && g[i+1] == '/' && (i == 1 || g[i-2] == '/') {
				// **/ at the start or after a /: any directories, none included.
				i++
				re.WriteString("(?:.*/)?")
			} else {
				re.WriteString(".*")
			}
		case c == '*':
			re.WriteString("[^/]*")
		case c == '?':
			re.WriteString("[^/]")
		case c == '{':
			if inBrace {
				return nil
			}
			inBrace, alts = true, 1
			re.WriteString("(?:")
		case c == ',' && inBrace:
			alts++
			re.WriteString("|")
		case c == '}' && inBrace:
			if alts < 2 {
				return nil
			}
			inBrace = false
			re.WriteString(")")
		case c == '[' || c == ']' || c == '\\' || c == '}':
			return nil
		case c == '.' && inBrace && i+1 < len(g) && g[i+1] == '.':
			return nil // a {n1..n2} range
		default:
			re.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	if inBrace {
		return nil
	}
	re.WriteString("$")
	r, err := regexp.Compile(re.String())
	if err != nil {
		return nil
	}
	return r
}

// indentProps holds the indentation properties after the sections that match have been applied in order. A value
// that is not valid is ignored, so it keeps the earlier one; unset removes the property.
type indentProps struct {
	style, size, tabWidth string
}

func (p *indentProps) set(k, v string) {
	var dst *string
	valid := false
	switch k {
	case "indent_style":
		dst, valid = &p.style, v == "tab" || v == "space"
	case "indent_size":
		dst, valid = &p.size, v == "tab" || indentWidth(v) > 0
	case "tab_width":
		dst, valid = &p.tabWidth, indentWidth(v) > 0
	default:
		return
	}
	if v == "unset" {
		*dst = ""
	} else if valid {
		*dst = v
	}
}

// indent maps the properties to an indent string: a tab for indent_style = tab; otherwise (space, or no style, since
// JSON formatters default to spaces) indent_size spaces, or tab_width spaces when indent_size = tab. Anything else
// decides nothing.
func (p indentProps) indent() string {
	if p.style == "tab" {
		return "\t"
	}
	n := indentWidth(p.size)
	if p.size == "tab" {
		n = indentWidth(p.tabWidth)
	}
	if n == 0 {
		return ""
	}
	return strings.Repeat(" ", n)
}

// indentWidth returns a width of 1 to maxIndentWidth written in decimal digits, or 0.
func indentWidth(v string) int {
	if v == "" || strings.Trim(v, "0123456789") != "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > maxIndentWidth {
		return 0
	}
	return n
}

// existingIndent returns the indentation of the first indented line of b (a file init replaces): a tab, or a run of
// 1 to maxIndentWidth spaces; "" for anything else, such as a one-line file or spaces followed by a tab.
func existingIndent(b []byte) string {
	lines := strings.Split(string(b), "\n")
	for _, line := range lines[min(1, len(lines)):] {
		line = strings.TrimSuffix(line, "\r")
		if line == "" || (line[0] != ' ' && line[0] != '\t') {
			continue
		}
		if line[0] == '\t' {
			return "\t"
		}
		n := len(line) - len(strings.TrimLeft(line, " "))
		if n == len(line) {
			continue // a line of spaces only says nothing
		}
		if line[n] == '\t' || n > maxIndentWidth {
			return ""
		}
		return line[:n]
	}
	return ""
}
