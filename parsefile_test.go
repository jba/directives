package directives

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, s string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(s), 0o666); err != nil {
			t.Fatal(err)
		}
		return p
	}
	eq := func(a, b []Decl) bool {
		return slices.EqualFunc(a, b, func(x, y Decl) bool {
			return x.Path == y.Path && slices.Equal(x.Prefixes, y.Prefixes)
		})
	}

	good := write("good", `// Directive prefixes.
module example.com/m

go 1.27

require example.com/dep v1.0.0

directives sc lint honnef.co/go/tools
directives (
	cl gvisor.dev/gvisor/tools/checklocks
	"q" "example.com/quoted" // comment
)
directive x example.com/old
other stuff here
`)
	got, err := ParseFile(good)
	if err != nil {
		t.Fatal(err)
	}
	want := []Decl{
		{[]string{"sc", "lint"}, "honnef.co/go/tools"},
		{[]string{"cl"}, "gvisor.dev/gvisor/tools/checklocks"},
		{[]string{"q"}, "example.com/quoted"},
	}
	if !eq(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}

	// Only directives lines, no module line.
	if got, err := ParseFile(write("bare", "directives x y example.com/x\n")); err != nil || !eq(got, []Decl{{[]string{"x", "y"}, "example.com/x"}}) {
		t.Errorf("bare: got %v, %v", got, err)
	}

	bad := write("bad", `directives Bad example.com/x
directives ok ""
directives (
	ok example.com/ok
	y Z example.com/y
)
directives other example.com/ok
directives example.com/alone
`)
	_, err = ParseFile(bad)
	if err == nil {
		t.Fatal("bad: got nil error")
	}
	for _, w := range []string{
		`bad:1: invalid directives line`,
		`bad:2: invalid directives line`,
		`bad:5: invalid directives line`,
		`bad:7: directives for example.com/ok repeats line 4`,
		`bad:8: invalid directives line`,
	} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("bad: error %q does not contain %q", err, w)
		}
	}
	if strings.Contains(err.Error(), ":4:") {
		t.Errorf("bad: unexpected error for line 4: %v", err)
	}

	// Syntax errors.
	if _, err := ParseFile(write("syntax", "directives (\n")); err == nil {
		t.Error("syntax: got nil error")
	}
	if _, err := ParseFile(filepath.Join(dir, "missing")); err == nil {
		t.Error("missing: got nil error")
	}
}

func TestParseVets(t *testing.T) {
	root := t.TempDir()
	write := func(rel, s string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o666); err != nil {
			t.Fatal(err)
		}
	}
	// Above the module: not read.
	write("go.vet", "directives above example.com/above\n")
	write("m/go.mod", "module example.com/m\n")
	write("m/go.vet", "module example.com/m\n\ndirectives a b example.com/x\ndirectives top example.com/top\nenable ./... example.com/check.Analyzer\n")
	write("m/p/go.vet", "directives c example.com/x\n")
	// m/p/q has no go.vet.
	write("m/p/q/r/go.vet", "directives (\n\tr example.com/r\n\ttop2 example.com/top\n)\n")
	if err := os.MkdirAll(filepath.Join(root, "m/p/q/r/s"), 0o777); err != nil {
		t.Fatal(err)
	}

	eq := func(a, b []Decl) bool {
		return slices.EqualFunc(a, b, func(x, y Decl) bool {
			return x.Path == y.Path && slices.Equal(x.Prefixes, y.Prefixes)
		})
	}
	for _, tc := range []struct {
		dir  string
		want []Decl
	}{
		{"m", []Decl{{[]string{"a", "b"}, "example.com/x"}, {[]string{"top"}, "example.com/top"}}},
		{"m/p", []Decl{{[]string{"c"}, "example.com/x"}, {[]string{"top"}, "example.com/top"}}},
		{"m/p/q/r/s", []Decl{
			{[]string{"r"}, "example.com/r"},
			{[]string{"top2"}, "example.com/top"},
			{[]string{"c"}, "example.com/x"},
		}},
	} {
		got, err := ParseVets(filepath.Join(root, tc.dir))
		if err != nil {
			t.Fatalf("%s: %v", tc.dir, err)
		}
		if !eq(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.dir, got, tc.want)
		}
	}

	// Errors in any file are reported.
	write("m/p/q/go.vet", "directives Bad example.com/y\n")
	if _, err := ParseVets(filepath.Join(root, "m/p/q/r")); err == nil || !strings.Contains(err.Error(), "invalid directives line") {
		t.Errorf("bad go.vet: got %v", err)
	}
}
