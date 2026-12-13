package directives

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
)

// newPass returns a Pass with the given files. Its OtherFiles are the keys
// of other, whose values are the files' contents for Pass.ReadFile.
func newPass(fset *token.FileSet, files []*ast.File, other map[string]string) *analysis.Pass {
	pass := &analysis.Pass{
		Fset:  fset,
		Files: files,
		ReadFile: func(name string) ([]byte, error) {
			if data, ok := other[name]; ok {
				return []byte(data), nil
			}
			return nil, os.ErrNotExist
		},
	}
	for name := range other {
		pass.OtherFiles = append(pass.OtherFiles, name)
	}
	slices.Sort(pass.OtherFiles)
	return pass
}

const srcA = `//chk:pkg on package
package p

//chk:simple
func F() {}

// G does something.
//chk:withargs   a  b   c   
//other:x
// chk:notadirective
//chk:
func G() {}

type T struct {
	//chk:field x
	X int
	Y int //chk:trailing
}

var (
	//chk:spec
	V int
)

//chk:one
//chk:two
var W int

func H() {
	//chk:loop
	for {
	}
}
`

const srcB = `package p

//other:inb
func K() {}
`

func TestNew(t *testing.T) {
	fset := token.NewFileSet()
	var files []*ast.File
	for i, src := range []string{srcA, srcB} {
		f, err := parser.ParseFile(fset, fmt.Sprintf("%c.go", 'a'+i), src, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	in := New(newPass(fset, files, nil))

	// Describe each node with directives as "line:Type" and its directives.
	var got []string
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			if n == nil {
				return false
			}
			ds := in.Directives(n)
			if len(ds) == 0 {
				return true
			}
			var strs []string
			for _, d := range ds {
				strs = append(strs, fmt.Sprintf("%s:%s(%s)", d.Tool, d.Name, d.Args))
			}
			got = append(got, fmt.Sprintf("%s %T %s", fset.Position(n.Pos()), n, strings.Join(strs, " ")))
			return true
		})
	}
	want := []string{
		"a.go:2:1 *ast.File chk:pkg(on package)",
		"a.go:5:1 *ast.FuncDecl chk:simple()",
		"a.go:12:1 *ast.FuncDecl chk:withargs(a  b   c) other:x() chk:()",
		"a.go:16:2 *ast.Field chk:field(x)",
		"a.go:17:2 *ast.Field chk:trailing()",
		"a.go:22:2 *ast.ValueSpec chk:spec()",
		"a.go:27:1 *ast.GenDecl chk:one() chk:two()",
		"a.go:31:2 *ast.ForStmt chk:loop()",
		"b.go:4:1 *ast.FuncDecl other:inb()",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestMalformedPositions(t *testing.T) {
	const src = "package p\n\n//chk:   bad args  \nfunc F() {}\n"
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "a.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	ds := New(newPass(fset, []*ast.File{f}, nil)).Directives(f.Decls[0])
	if len(ds) != 1 {
		t.Fatalf("got %d directives, want 1", len(ds))
	}
	d := ds[0]
	if d.Name != "" || d.Args != "bad args" {
		t.Errorf("got Name %q Args %q, want malformed with Args %q", d.Name, d.Args, "bad args")
	}
	if got, want := fset.Position(d.ArgsPos).Column, len("//chk:   ")+1; got != want {
		t.Errorf("ArgsPos column = %d, want %d", got, want)
	}
}
