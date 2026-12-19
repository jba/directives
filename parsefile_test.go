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

	good := write("good", `// Directive prefixes.
module example.com/m

go 1.27

require example.com/dep v1.0.0

directive sc honnef.co/go/tools
directive (
	cl gvisor.dev/gvisor/tools/checklocks
	"q" "example.com/quoted" // comment
)
directive lint honnef.co/go/tools
other stuff here
`)
	got, err := ParseFile(good)
	if err != nil {
		t.Fatal(err)
	}
	want := []Decl{
		{"sc", "honnef.co/go/tools"},
		{"cl", "gvisor.dev/gvisor/tools/checklocks"},
		{"q", "example.com/quoted"},
		{"lint", "honnef.co/go/tools"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}

	// Only directive lines, no module line.
	if got, err := ParseFile(write("bare", "directive x example.com/x\n")); err != nil || !slices.Equal(got, []Decl{{"x", "example.com/x"}}) {
		t.Errorf("bare: got %v, %v", got, err)
	}

	bad := write("bad", `directive Bad example.com/x
directive x
directive (
	ok example.com/ok
	y a b
)
directive z ""
`)
	_, err = ParseFile(bad)
	if err == nil {
		t.Fatal("bad: got nil error")
	}
	for _, w := range []string{
		`bad:1: invalid directive prefix "Bad"`,
		`bad:2: invalid directive line`,
		`bad:5: invalid directive line`,
		`bad:7: empty directive path`,
	} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("bad: error %q does not contain %q", err, w)
		}
	}
	if strings.Contains(err.Error(), ":4:") {
		t.Errorf("bad: unexpected error for line 4: %v", err)
	}

	// Syntax errors.
	if _, err := ParseFile(write("syntax", "directive (\n")); err == nil {
		t.Error("syntax: got nil error")
	}
	if _, err := ParseFile(filepath.Join(dir, "missing")); err == nil {
		t.Error("missing: got nil error")
	}
}
