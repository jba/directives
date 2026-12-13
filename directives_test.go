package directives

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"
	"golang.org/x/tools/go/analysis/passes/inspect"
)

// newPass returns a Pass with the given files.
func newPass(fset *token.FileSet, files []*ast.File) *analysis.Pass {
	return &analysis.Pass{Fset: fset, Files: files}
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
	in := New(newPass(fset, files), nil)

	// Describe each node with directives as "line:Type" and its directives.
	var got []string
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			if n == nil {
				return false
			}
			ds := in.ForNode(n)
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
	ds := New(newPass(fset, []*ast.File{f}), nil).ForNode(f.Decls[0])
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
//go:directive chk "unterminated

package p

//chk:d1
//def:d2
var V int
`,
		// Arguments may be quoted.
		"e.go": `//go:directive "chk" "` + thisPath + `"

package p

//chk:e1
//def:e2
var W int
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
	in := New(newPass(fset, astFiles), nil)

	var logbuf bytes.Buffer
	log.SetOutput(&logbuf)
	out := in.Filter(testAnalyzer, "def")
	log.SetOutput(os.Stderr)

	got := describe(fset, astFiles, out)
	want := []string{
		"a.go:12:1 *ast.FuncDecl chk:a1() xyz:a3() chk:(malformed)",
		"b.go:7:1 *ast.FuncDecl def:b2()",
		"c.go:5:2 *ast.Field def:c1()",
		"d.go:9:1 *ast.GenDecl def:d2()",
		"e.go:7:1 *ast.GenDecl chk:e1()",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, want := range []string{"d.go:1:1: invalid //go:directive", "d.go:2:1: invalid //go:directive", "d.go:3:1: invalid //go:directive: "} {
		if !strings.Contains(logbuf.String(), want) {
			t.Errorf("log %q does not contain %q", logbuf.String(), want)
		}
	}

	// The original is unchanged.
	if n := len(describe(fset, astFiles, in)); n != 9 {
		t.Errorf("original Inspector has %d nodes with directives, want 9", n)
	}

	// An analyzer from another package sees "other" in a.go and b.go,
	// and the default prefix elsewhere.
	log.SetOutput(io.Discard)
	got = describe(fset, astFiles, in.Filter(inspect.Analyzer, "def"))
	log.SetOutput(os.Stderr)
	want = []string{
		"a.go:12:1 *ast.FuncDecl other:a4()",
		"c.go:5:2 *ast.Field def:c1()",
		"d.go:9:1 *ast.GenDecl def:d2()",
		"e.go:7:1 *ast.GenDecl def:e2()",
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
			if ds := in.ForNode(n); len(ds) > 0 {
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

func TestDecls(t *testing.T) {
	files := map[string]string{
		// No //go:directive: the decls apply.
		"a.go": `package p

//ini:a1
//two:a2
//def:a3
//zzz:a4
func A() {}
`,
		// A //go:directive for this analyzer overrides them.
		"b.go": `//go:directive own ` + thisPath + `

package p

//ini:b1
//own:b2
//def:b3
func B() {}
`,
		// A //go:directive for another analyzer does not.
		"c.go": `//go:directive zzz example.com/other

package p

//ini:c1
//zzz:c2
func C() {}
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
	check := func(name string, in *Inspector, want []string) {
		t.Helper()
		got := describe(fset, astFiles, in.Filter(testAnalyzer, "def"))
		if !slices.Equal(got, want) {
			t.Errorf("%s: got:\n%s\nwant:\n%s", name, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}

	// Without decls, the default applies where there is no override.
	check("no decls", New(newPass(fset, astFiles), nil), []string{
		"a.go:7:1 *ast.FuncDecl def:a3()",
		"b.go:8:1 *ast.FuncDecl own:b2()",
	})

	decls := []Decl{
		{"ini", thisPath},
		{"two", thisPath},
		{"zzz", "example.com/other"}, // for another analyzer
	}
	check("decls", New(newPass(fset, astFiles), decls), []string{
		"a.go:7:1 *ast.FuncDecl ini:a1() two:a2()",
		"b.go:8:1 *ast.FuncDecl own:b2()",
		"c.go:7:1 *ast.FuncDecl ini:c1()",
	})
}

func TestFilterNilAnalyzer(t *testing.T) {
	const src = `//go:directive own ` + thisPath + `
//go:directive "bad

package p

//own:a1
//ini:a2
//def:a3
//def:a4 x
func A() {}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "a.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	in := New(newPass(fset, []*ast.File{f}), []Decl{{"ini", thisPath}})

	// //go:directive lines and decls are ignored, and the invalid
	// //go:directive is not even examined (so not logged).
	var logbuf bytes.Buffer
	log.SetOutput(&logbuf)
	out := in.Filter(nil, "def")
	log.SetOutput(os.Stderr)

	got := describe(fset, []*ast.File{f}, out)
	want := []string{"a.go:10:1 *ast.FuncDecl def:a3() def:a4(x)"}
	if !slices.Equal(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if logbuf.Len() != 0 {
		t.Errorf("unexpected log output: %q", logbuf.String())
	}
}

func TestAll(t *testing.T) {
	const src = `//chk:pkg
package p

//chk:a1
//def:a2
func A() {}

type T struct {
	X int //chk:x
}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "a.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	in := New(newPass(fset, []*ast.File{f}), nil)

	var got []string
	for d := range in.All() {
		got = append(got, fmt.Sprintf("%s %s:%s", fset.Position(d.Slash), d.Tool, d.Name))
	}
	// In position order.
	want := []string{"a.go:1:1 chk:pkg", "a.go:4:1 chk:a1", "a.go:5:1 def:a2", "a.go:9:8 chk:x"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}

	// Early exit.
	n := 0
	for range in.All() {
		n++
		break
	}
	if n != 1 {
		t.Errorf("after break, n = %d, want 1", n)
	}

	// Filtered.
	got = nil
	for d := range in.Filter(nil, "def").All() {
		got = append(got, d.Tool+":"+d.Name)
	}
	if want := []string{"def:a2"}; !slices.Equal(got, want) {
		t.Errorf("filtered: got %v, want %v", got, want)
	}
}

// reporter reports, as a fact on each declared object, the directives meant
// for it, using Analyzer's result. Its Run is in this package, so the
// //go:directive in testdata/src/a selects the chk prefix.
var reporter = &analysis.Analyzer{
	Name:      "reporter",
	Doc:       "test",
	Requires:  []*analysis.Analyzer{Analyzer},
	Run:       reporterRun,
	FactTypes: []analysis.Fact{(*dirFact)(nil)},
}

type dirFact struct{ S string }

func (*dirFact) AFact()           {}
func (f *dirFact) String() string { return f.S }

func reporterRun(pass *analysis.Pass) (any, error) {
	in := pass.ResultOf[Analyzer].(*Inspector).Filter(pass.Analyzer, "def")
	ast.Inspect(pass.Files[0], func(n ast.Node) bool {
		var id *ast.Ident
		switch n := n.(type) {
		case *ast.FuncDecl:
			id = n.Name
		case *ast.Field:
			id = n.Names[0]
		default:
			return true
		}
		for _, d := range in.ForNode(n) {
			pass.ExportObjectFact(pass.TypesInfo.Defs[id], &dirFact{fmt.Sprintf("%s:%s(%s)", d.Tool, d.Name, d.Args)})
		}
		return true
	})
	return nil, nil
}

func TestAnalyzer(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), reporter, "a")
}

func TestForLine(t *testing.T) {
	const src = `package p

//chk:above
func F() { //chk:trailing
	x := 1 //chk:stmt
	_ = x
	//chk:before
	if x > 0 {
	}
	y := []int{ //chk:multi
		1,
		2,
	}
	_ = y
}

//chk:a
//chk:b
var V int
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "a.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	tf := fset.File(f.Pos())
	in := New(newPass(fset, []*ast.File{f}), nil)

	for line, want := range map[int][]string{
		1:  nil,
		3:  {"above"},
		4:  {"trailing"},
		5:  {"stmt"},
		6:  nil,
		7:  {"before"},
		8:  nil,
		10: {"multi"},
		11: nil,
		17: {"a"},
		18: {"b"},
		19: nil,
	} {
		// Any position on the line will do: use the line's last column.
		pos := tf.LineStart(line)
		if line < tf.LineCount() {
			pos = tf.LineStart(line+1) - 1
		}
		var got []string
		for _, d := range in.ForLine(pos) {
			got = append(got, d.Name)
		}
		if !slices.Equal(got, want) {
			t.Errorf("line %d: got %v, want %v", line, got, want)
		}
	}
	if got := in.ForLine(token.NoPos); got != nil {
		t.Errorf("NoPos: got %v, want nil", got)
	}

	// Filtering keeps the line index consistent.
	out := in.Filter(nil, "other")
	if got := out.ForLine(tf.LineStart(3)); got != nil {
		t.Errorf("filtered: got %v, want nil", got)
	}
}

func TestForNodeConcurrentAndFiltered(t *testing.T) {
	const src = `package p

//chk:a
//def:b
func A() {}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "a.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	in := New(newPass(fset, []*ast.File{f}), nil)
	fn := f.Decls[0]

	// The first calls race to build the map.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if got := len(in.ForNode(fn)); got != 2 {
				t.Errorf("got %d directives, want 2", got)
			}
		})
	}
	wg.Wait()

	// A filtered Inspector associates only its own directives.
	ds := in.Filter(nil, "def").ForNode(fn)
	if len(ds) != 1 || ds[0].Name != "b" {
		t.Errorf("filtered: got %v, want [def:b]", ds)
	}
}

func TestForLineFiles(t *testing.T) {
	// The last line has no newline, and the files are given out of
	// position order.
	fset := token.NewFileSet()
	var files []*ast.File
	for _, src := range []string{"package p\n\nvar X int //chk:x", "package p\n\nvar Y int //chk:y\n"} {
		f, err := parser.ParseFile(fset, "", src, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	slices.Reverse(files)
	in := New(newPass(fset, files), nil)

	for _, f := range files {
		ds := in.ForLine(f.Decls[0].Pos())
		want := f.Decls[0].(*ast.GenDecl).Specs[0].(*ast.ValueSpec).Names[0].Name
		if len(ds) != 1 || ds[0].Name != strings.ToLower(want) {
			t.Errorf("%s: got %v", want, ds)
		}
		if ds := in.ForLine(f.Package); ds != nil {
			t.Errorf("package line: got %v, want nil", ds)
		}
	}
	var got []string
	for d := range in.All() {
		got = append(got, d.Name)
	}
	if want := []string{"x", "y"}; !slices.Equal(got, want) {
		t.Errorf("All: got %v, want %v", got, want)
	}
}
