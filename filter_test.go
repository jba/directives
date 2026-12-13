package directives

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
)

// testAnalyzer's Run is in this package, so its path is github.com/jba/directives.
var testAnalyzer = &analysis.Analyzer{Name: "test", Doc: "test", Run: testRun}

func testRun(*analysis.Pass) (any, error) { return nil, nil }

const thisPath = "github.com/jba/directives"

func TestAnalyzerPkgPath(t *testing.T) {
	if got := analyzerPkgPath(testAnalyzer); got != thisPath {
		t.Errorf("got %q, want %q", got, thisPath)
	}
	closure := &analysis.Analyzer{Run: func(*analysis.Pass) (any, error) { return nil, nil }}
	if got := analyzerPkgPath(closure); got != thisPath {
		t.Errorf("closure: got %q, want %q", got, thisPath)
	}
	if got := analyzerPkgPath(&analysis.Analyzer{}); got != "" {
		t.Errorf("nil Run: got %q, want empty", got)
	}
}

func TestFuncPkgPath(t *testing.T) {
	for _, test := range []struct{ name, want string }{
		{"example.com/a/b.run", "example.com/a/b"},
		{"example.com/a/b.(*T).run", "example.com/a/b"},
		{"example.com/a/b.init.func1", "example.com/a/b"},
		{"example.com/a/b%2ev2.run", "example.com/a/b.v2"},
		{"gopkg.in/yaml%2ev3.run", "gopkg.in/yaml.v3"},
		{"main.run", "main"},
		{"fmt.Println", "fmt"},
		{"nodot", ""},
	} {
		if got := funcPkgPath(test.name); got != test.want {
			t.Errorf("funcPkgPath(%q) = %q, want %q", test.name, got, test.want)
		}
	}
}

func TestFilter(t *testing.T) {
	files := map[string]string{
		// Declares chk and xyz for this package's analyzers; other is for another.
		"a.go": `//go:directive chk ` + thisPath + `
//go:directive xyz ` + thisPath + `
//go:directive other golang.org/x/tools/go/analysis/passes/inspect

package p

//chk:a1
//def:a2
//xyz:a3
//other:a4
//chk: malformed
func A() {}
`,
		// Declares only for another analyzer: the default prefix applies.
		"b.go": `//go:directive other golang.org/x/tools/go/analysis/passes/inspect

package p

//chk:b1
//def:b2
func B() {}
`,
		// No //go:directive: the default prefix applies.
		"c.go": `package p

type T struct {
	//def:c1
	X int //chk:c2
}
`,
		// Invalid //go:directive lines are ignored (and logged).
		"d.go": `//go:directive chk
//go:directive Bad ` + thisPath + `

package p

//chk:d1
//def:d2
var V int
`,
	}
	fset := token.NewFileSet()
	var astFiles []*ast.File
	for _, name := range slices.Sorted(maps.Keys(files)) {
		f, err := parser.ParseFile(fset, name, files[name], parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		astFiles = append(astFiles, f)
	}
	in := New(newPass(fset, astFiles, nil))

	var logbuf bytes.Buffer
	log.SetOutput(&logbuf)
	out := in.Filter(testAnalyzer, "def")
	log.SetOutput(os.Stderr)

	got := describe(fset, astFiles, out)
	want := []string{
		"a.go:12:1 *ast.FuncDecl chk:a1() xyz:a3() chk:(malformed)",
		"b.go:7:1 *ast.FuncDecl def:b2()",
		"c.go:5:2 *ast.Field def:c1()",
		"d.go:8:1 *ast.GenDecl def:d2()",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, want := range []string{"d.go:1:1: invalid //go:directive", "d.go:2:1: invalid //go:directive"} {
		if !strings.Contains(logbuf.String(), want) {
			t.Errorf("log %q does not contain %q", logbuf.String(), want)
		}
	}

	// The original is unchanged.
	if n := len(describe(fset, astFiles, in)); n != 7 {
		t.Errorf("original Inspector has %d nodes with directives, want 7", n)
	}

	// An analyzer from another package sees "other" in a.go and b.go,
	// and the default prefix elsewhere.
	got = describe(fset, astFiles, in.Filter(inspect.Analyzer, "def"))
	want = []string{
		"a.go:12:1 *ast.FuncDecl other:a4()",
		"c.go:5:2 *ast.Field def:c1()",
		"d.go:8:1 *ast.GenDecl def:d2()",
	}
	if !slices.Equal(got, want) {
		t.Errorf("inspect.Analyzer: got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// describe describes each node of files that has directives in in.
func describe(fset *token.FileSet, files []*ast.File, in *Inspector) []string {
	var got []string
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			if n == nil {
				return false
			}
			if ds := in.Directives(n); len(ds) > 0 {
				var strs []string
				for _, d := range ds {
					strs = append(strs, fmt.Sprintf("%s:%s(%s)", d.Tool, d.Name, d.Args))
				}
				got = append(got, fmt.Sprintf("%s %T %s", fset.Position(n.Pos()), n, strings.Join(strs, " ")))
			}
			return true
		})
	}
	return got
}
