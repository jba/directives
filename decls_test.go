package directives

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"log"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestParseDirectiveDecls(t *testing.T) {
	const src = `// Directive prefixes of this package.
directive chk example.com/chk
directive (
	dbc  github.com/jba/dbc // contracts
	lint2 honnef.co/go/tools
)
`
	got, err := parseDirectiveDecls("go.directives", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	want := []Decl{
		{"chk", "example.com/chk"},
		{"dbc", "github.com/jba/dbc"},
		{"lint2", "honnef.co/go/tools"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestParseDirectiveDeclsErrors(t *testing.T) {
	for _, test := range []struct {
		src, wantErr string
	}{
		{"require example.com/m v1.0.0", `go.directives:1: unknown verb "require" (want "directive")`},
		{"module m", `unknown verb "module"`},
		{"directive chk", "usage: directive PREFIX PATH"},
		{"directive chk a b", "usage: directive PREFIX PATH"},
		{"directive (\n\tchk\n)", "go.directives:2: usage: directive PREFIX PATH"},
		{"directive Chk example.com/chk", `invalid prefix "Chk"`},
		{"directive go-vet example.com/chk", `invalid prefix "go-vet"`},
		{`directive "chk" example.com/chk`, "arguments must not be quoted"},
		{"directive chk `example.com/chk`", "arguments must not be quoted"},
		{"directive chk example.com/chk )", "go.directives:1:"}, // modfile syntax error
	} {
		decls, err := parseDirectiveDecls("go.directives", []byte(test.src))
		if err == nil || !strings.Contains(err.Error(), test.wantErr) {
			t.Errorf("%q: got error %v, want %q", test.src, err, test.wantErr)
		}
		if len(decls) != 0 {
			t.Errorf("%q: got decls %v, want none", test.src, decls)
		}
	}

	// Valid declarations are kept when others are invalid.
	decls, err := parseDirectiveDecls("go.directives", []byte("directive BAD x\ndirective ok y\n"))
	if err == nil || !slices.Equal(decls, []Decl{{"ok", "y"}}) {
		t.Errorf("got %v, %v; want [{ok y}] and an error", decls, err)
	}
}

func TestNewDirectivesFile(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "/p/a.go", "package p\n", parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	files := []*ast.File{f}

	// No go.directives file.
	if in := New(newPass(fset, files, map[string]string{"/p/x.s": ""})); in.goDirectiveDecls != nil {
		t.Errorf("got %v, want nil", in.goDirectiveDecls)
	}

	// A valid one.
	in := New(newPass(fset, files, map[string]string{
		"/p/x.s":           "",
		"/p/go.directives": "directive chk example.com/chk\n",
	}))
	if want := []Decl{{"chk", "example.com/chk"}}; !slices.Equal(in.goDirectiveDecls, want) {
		t.Errorf("got %v, want %v", in.goDirectiveDecls, want)
	}

	// An invalid one: the error is logged.
	var buf bytes.Buffer
	log.SetOutput(&buf)
	in = New(newPass(fset, files, map[string]string{"/p/go.directives": "directive X y\n"}))
	log.SetOutput(os.Stderr)
	if !strings.Contains(buf.String(), `/p/go.directives:1: invalid prefix "X"`) {
		t.Errorf("log output %q does not report the error", buf.String())
	}
	if len(in.goDirectiveDecls) != 0 {
		t.Errorf("got %v, want none", in.goDirectiveDecls)
	}
}
