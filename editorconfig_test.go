package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompileGlob(t *testing.T) {
	const name = ".sail-worktree.json"
	for _, tc := range []struct {
		glob, path string
		want       bool
	}{
		{"*", name, true},
		{"*", "laravel/" + name, true},
		{"*.json", name, true},
		{"*.json", "a/b/" + name, true},
		{"*.{json,yml}", name, true},
		{"*.{yml,yaml}", name, false},
		{"{*.json,*.md}", name, true},
		{"**", "laravel/" + name, true},
		{"**.json", "laravel/" + name, true},
		{name, name, true},
		{name, "laravel/" + name, true},
		{".sail-worktree.jso?", name, true},
		{"*.md", name, false},
		{"composer.json", name, false},
		{"laravel/" + name, "laravel/" + name, true},
		{"/laravel/" + name, "laravel/" + name, true},
		{"laravel/" + name, name, false},
		{"laravel/" + name, "x/laravel/" + name, false},
		{"laravel/*.json", "laravel/" + name, true},
		{"laravel/*.json", "laravel/sub/" + name, false},
		{"laravel/**/*.json", "laravel/" + name, true},
		{"laravel/**/*.json", "laravel/a/b/" + name, true},
		{"**/*.json", name, true},
		{"/*.json", name, true},
		{"/*.json", "laravel/" + name, false},
		// Outside the subset: never matches.
		{"[.]sail-worktree.json", name, false},
		{"*.{json}", name, false},
		{"*.{json,{yml,yaml}}", name, false},
		{"{1..3}*", name, false},
		{"\\*", name, false},
		{"*.{json,yml", name, false},
		{"*.json}", name, false},
		{"", name, false},
		{"]", name, false},
	} {
		got := false
		if re := compileGlob(tc.glob); re != nil {
			got = re.MatchString(tc.path)
		}
		if got != tc.want {
			t.Errorf("glob %q on %q = %v, want %v", tc.glob, tc.path, got, tc.want)
		}
	}
	// A huge glob compiles or is ignored; it never panics.
	_ = compileGlob(strings.Repeat("{a,b}", 5000))
}

func TestParseEditorconfigNeverPanics(t *testing.T) {
	for _, s := range []string{"", "\uFEFF", "[", "]", "[]", "=", "[*]\n=\n", "root", "[*]\nindent_size", "\r\n\r\n"} {
		f := parseEditorconfig(s)
		var p indentProps
		for _, sec := range f.sections {
			for _, kv := range sec.props {
				p.set(kv[0], kv[1])
			}
		}
		if got := p.indent(); got != "" {
			t.Errorf("%q gives indent %q", s, got)
		}
	}
}

func TestIndentProps(t *testing.T) {
	for _, tc := range []struct {
		props string
		want  string
	}{
		{"indent_style = space\nindent_size = 4", "    "},
		{"indent_size = 4", "    "},
		{"INDENT_STYLE = TAB\nindent_size = 4", "\t"},
		{"indent_style = tab", "\t"},
		{"indent_style = space", ""},
		{"indent_style = space\nindent_size = tab\ntab_width = 3", "   "},
		{"indent_size = tab", ""},
		{"tab_width = 8", ""},
		{"indent_size = 16", strings.Repeat(" ", 16)},
		{"indent_size = 17", ""},
		{"indent_size = 0", ""},
		{"indent_size = +4", ""},
		{"indent_size = 4 # four", ""},
		{"indent_size = 4\nindent_size = 99", "    "},
		{"indent_size = 4\nindent_size = 2", "  "},
		{"indent_size = 4\nindent_size = unset", ""},
		{"indent_style = tab\nindent_style = unset\nindent_size = 3", "   "},
		{"indent_style = tabs\nindent_size = 3", "   "},
	} {
		f := parseEditorconfig("[*]\n" + tc.props + "\n")
		var p indentProps
		for _, kv := range f.sections[0].props {
			p.set(kv[0], kv[1])
		}
		if got := p.indent(); got != tc.want {
			t.Errorf("%q gives %q, want %q", tc.props, got, tc.want)
		}
	}
}

func TestExistingIndent(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"{\n  \"compose\": \"x\"\n}\n", "  "},
		{"{\n    \"compose\": \"x\"\n}\n", "    "},
		{"{\r\n    \"compose\": \"x\"\r\n}\r\n", "    "},
		{"{\n\t\"compose\": \"x\"\n}\n", "\t"},
		{"{\n  \t\"compose\": \"x\"\n}\n", ""},
		{"{\n" + strings.Repeat(" ", 17) + "\"compose\": \"x\"\n}\n", ""},
		{"{\n" + strings.Repeat(" ", 16) + "\"compose\": \"x\"\n}\n", strings.Repeat(" ", 16)},
		{"{\"compose\": \"x\"}\n", ""},
		{"  {\"compose\": \"x\"}", ""},
		{"{\n   \n   \"compose\": \"x\"\n}\n", "   "},
		{"", ""},
	} {
		if got := existingIndent([]byte(tc.in)); got != tc.want {
			t.Errorf("existingIndent(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// ecTree writes .editorconfig files below a fresh directory and returns it with the worktree root top inside it.
func ecTree(t *testing.T, files map[string]string) (parent, top string) {
	t.Helper()
	parent = realTempDir(t)
	top = filepath.Join(parent, "app")
	if err := os.MkdirAll(filepath.Join(top, "laravel"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		writeFile(t, filepath.Join(parent, filepath.FromSlash(name)), content)
	}
	return parent, top
}

func TestEditorconfigIndentWalk(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"none", nil, ""},
		{"root file", map[string]string{"app/.editorconfig": "root = true\n[*]\nindent_size = 4\n"}, "    "},
		{"only markdown", map[string]string{"app/.editorconfig": "[*.md]\nindent_size = 4\n"}, ""},
		{"closer file wins", map[string]string{
			"app/.editorconfig":         "root = true\n[*]\nindent_size = 4\n",
			"app/laravel/.editorconfig": "[*.json]\nindent_style = tab\n",
		}, "\t"},
		{"later section wins", map[string]string{
			"app/.editorconfig": "[*.json]\nindent_size = 2\n[*]\nindent_size = 4\n",
		}, "    "},
		{"outer file still applies", map[string]string{
			"app/.editorconfig":         "[*]\nindent_style = space\nindent_size = 4\n",
			"app/laravel/.editorconfig": "[*.md]\nindent_size = 2\n",
		}, "    "},
		{"root = true stops the walk", map[string]string{
			"app/.editorconfig":         "[*]\nindent_size = 4\n",
			"app/laravel/.editorconfig": "root = TRUE\n[*.md]\nindent_size = 2\n",
		}, ""},
		{"never above the worktree root", map[string]string{".editorconfig": "[*]\nindent_style = tab\n"}, ""},
		{"path glob from the root", map[string]string{"app/.editorconfig": "[laravel/.sail-worktree.json]\nindent_size = 3\n"}, "   "},
		{"path glob relative to its own directory", map[string]string{"app/.editorconfig": "[/.sail-worktree.json]\nindent_size = 3\n"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, top := ecTree(t, tc.files)
			got, err := editorconfigIndent(top, filepath.Join(top, "laravel"), configName)
			if err != nil || got != tc.want {
				t.Errorf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestEditorconfigIndentUnreadable(t *testing.T) {
	_, top := ecTree(t, map[string]string{"app/.editorconfig": "[*]\nindent_size = 4\n"})
	dir := filepath.Join(top, "laravel", ".editorconfig")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := editorconfigIndent(top, filepath.Join(top, "laravel"), configName); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("a directory named .editorconfig: %v", err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "[*]\n"+strings.Repeat("#", maxSmallFile))
	if _, err := editorconfigIndent(top, filepath.Join(top, "laravel"), configName); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("an oversized .editorconfig: %v", err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	// A dangling link is not taken for a missing file: the walk would read past what it was meant to say.
	symlinkOrSkip(t, filepath.Join(top, "missing"), dir)
	if _, err := editorconfigIndent(top, filepath.Join(top, "laravel"), configName); err == nil || !strings.Contains(err.Error(), "link to a missing file") {
		t.Errorf("a dangling .editorconfig link: %v", err)
	}
}
