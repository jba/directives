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
