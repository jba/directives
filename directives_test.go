package directives

import (
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"
	"golang.org/x/tools/go/analysis/passes/inspect"
)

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
	in := New(fset, files, nil)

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
		"a.go:12:1 *ast.FuncDecl chk:withargs(a  b   c) other:x()",
		"a.go:16:2 *ast.Field chk:field(x)",
		"a.go:17:2 *ast.Field chk:trailing()",
		"a.go:22:2 *ast.ValueSpec chk:spec()",
		"a.go:27:1 *ast.GenDecl chk:one() chk:two()",
		"a.go:31:2 *ast.ForStmt chk:loop()",
		"b.go:4:1 *ast.FuncDecl other:inb()",
	}
	if got, want := errStrings(in), []string{`a.go:11: malformed directive "//chk:"`}; !slices.Equal(got, want) {
		t.Errorf("Errors: got %q, want %q", got, want)
	}
	if !slices.Equal(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestErrors(t *testing.T) {
	const src = `//go:directives
//go:directives Bad x
//go:directives chk "unterminated
//go:directives chk a b
//go:directives chk ok

package p

//go:directives late x
//chk:   bad args
//chk:Upper
//http://example.com
// chk: not a directive (space after //)
//Note: not a tool (upper case)
//chk:fine
func F() {}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "a.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	in := New(fset, []*ast.File{f}, nil)
	want := []string{
		`a.go:1: invalid //go:directives: want //go:directives PREFIX... PATH`,
		`a.go:2: invalid //go:directives: want //go:directives PREFIX... PATH`,
		`a.go:3: invalid //go:directives: `,
		`a.go:4: //go:directives declares prefix "a", which no directive in the package uses`,
		`a.go:9: //go:directives must precede the package clause`,
		`a.go:10: malformed directive "//chk:   bad args"`,
		`a.go:11: malformed directive "//chk:Upper"`,
		`a.go:12: malformed directive "//http://example.com"`,
	}
	got := errStrings(in)
	if len(got) != len(want) {
		t.Fatalf("got %d errors, want %d:\n%s", len(got), len(want), strings.Join(got, "\n"))
	}
	for i := range got {
		if !strings.HasPrefix(got[i], want[i]) {
			t.Errorf("error %d: got %q, want prefix %q", i, got[i], want[i])
		}
	}
	// Errors are *Errors with their details.
	var e0, e9 *Error
	if !errors.As(in.Errors()[3], &e0) || !errors.As(in.Errors()[5], &e9) {
		t.Fatal("errors are not *Error")
	}
	if e0.Path != "b" || e0.Tool != "" || e0.Position.Line != 4 || fset.Position(e0.Pos).Line != 4 {
		t.Errorf("//go:directives chk a b: got %+v", e0)
	}
	if e9.Tool != "chk" || e9.Path != "" || e9.Msg != `malformed directive "//chk:   bad args"` {
		t.Errorf("//chk:   bad args: got %+v", e9)
	}
	// Errors are not cloned.
	if e1, e2 := in.Errors(), in.Errors(); &e1[0] != &e2[0] {
		t.Error("Errors returned different slices")
	}
	// Malformed directives are not directives. (A misplaced
	// //go:directives is still a directive.)
	var names []string
	for _, d := range in.ForNode(f.Decls[0]) {
		names = append(names, d.Tool+":"+d.Name)
	}
	if want := []string{"go:directives", "chk:fine"}; !slices.Equal(names, want) {
		t.Errorf("ForNode: got %v, want %v", names, want)
	}
	// A filtered Inspector keeps the malformed directives of its prefixes.
	if got, want := errStrings(in.Filter(nil, "chk")), []string{
		`a.go:10: malformed directive "//chk:   bad args"`,
		`a.go:11: malformed directive "//chk:Upper"`,
	}; !slices.Equal(got, want) {
		t.Errorf("Filter(nil, chk): got %q, want %q", got, want)
	}
}

// errStrings returns the messages of in.Errors().
func errStrings(in *Inspector) []string {
	var s []string
	for _, err := range in.Errors() {
		s = append(s, err.Error())
	}
	return s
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
		"a.go": `//go:directives chk xyz ` + thisPath + `
//go:directives other golang.org/x/tools/go/analysis/passes/inspect

package p

//chk:a1
//def:a2
//xyz:a3
//other:a4
//chk: malformed
func A() {}
`,
		// Declares only for another analyzer. The declarations of a.go
		// and e.go apply to the whole package, so the default prefix does not.
		"b.go": `//go:directives other golang.org/x/tools/go/analysis/passes/inspect

package p

//chk:b1
//def:b2
func B() {}
`,
		// No //go:directives: those of the package apply.
		"c.go": `package p

type T struct {
	//def:c1
	X int //chk:c2
}
`,
		// Invalid //go:directives lines are ignored (and are errors).
		"d.go": `//go:directives chk ""
//go:directives Bad ` + thisPath + `
//go:directives chk "unterminated

package p

//chk:d1
//def:d2
var V int
`,
		// Arguments may be quoted. A repeated line must have the same prefixes.
		"e.go": `//go:directives "xyz" chk "` + thisPath + `"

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
	in := New(fset, astFiles, nil)

	out := in.Filter(testAnalyzer, "def")

	got := describe(fset, astFiles, out)
	want := []string{
		"a.go:11:1 *ast.FuncDecl chk:a1() xyz:a3()",
		"b.go:7:1 *ast.FuncDecl chk:b1()",
		"c.go:5:2 *ast.Field chk:c2()",
		"d.go:9:1 *ast.GenDecl chk:d1()",
		"e.go:7:1 *ast.GenDecl chk:e1()",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// The base Inspector has all the errors. The filtered one has the
	// malformed chk directive in a.go, where chk is the analyzer's,
	// and the invalid //go:directives whose PATH is the analyzer's.
	// (d.go:1 has no PATH, and d.go:3 cannot be parsed.)
	if got := len(in.Errors()); got != 4 {
		t.Errorf("base Inspector has %d errors, want 4: %v", got, in.Errors())
	}
	wantErrs := []string{
		`a.go:10: malformed directive "//chk: malformed"`,
		`d.go:2: invalid //go:directives: want //go:directives PREFIX... PATH`,
	}
	if got := errStrings(out); !slices.Equal(got, wantErrs) {
		t.Errorf("Errors: got %q, want %q", got, wantErrs)
	}

	// The original is unchanged.
	if n := len(describe(fset, astFiles, in)); n != 9 {
		t.Errorf("original Inspector has %d nodes with directives, want 9", n)
	}

	// An analyzer from another package sees "other" in every file.
	other := in.Filter(inspect.Analyzer, "def")
	got = describe(fset, astFiles, other)
	if errs := other.Errors(); errs != nil {
		t.Errorf("inspect.Analyzer: unexpected errors %v", errs)
	}
	want = []string{
		"a.go:11:1 *ast.FuncDecl other:a4()",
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
		// No //go:directives: the decls apply.
		"a.go": `package p

//ini:a1
//two:a2
//def:a3
//zzz:a4
func A() {}
`,
		// A //go:directives for this analyzer replaces them, in every file.
		"b.go": `//go:directives own ` + thisPath + `

package p

//ini:b1
//own:b2
//def:b3
func B() {}
`,
		// A //go:directives for another analyzer does not.
		"c.go": `//go:directives zzz example.com/other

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

	// Without decls, the package's //go:directives applies to every file,
	// so the default prefix does not apply.
	check("no decls", New(fset, astFiles, nil), []string{
		"b.go:8:1 *ast.FuncDecl own:b2()",
	})

	decls := []Decl{
		{[]string{"ini"}, thisPath},
		{[]string{"two"}, thisPath}, // combined with the previous
		{[]string{"zzz"}, "example.com/other"},
	}
	// The package's //go:directives for this analyzer takes precedence.
	check("decls", New(fset, astFiles, decls), []string{
		"b.go:8:1 *ast.FuncDecl own:b2()",
	})
	// Without it, the decls apply to every file.
	check("decls only", New(fset, []*ast.File{astFiles[0], astFiles[2]}, decls), []string{
		"a.go:7:1 *ast.FuncDecl ini:a1() two:a2()",
		"c.go:7:1 *ast.FuncDecl ini:c1()",
	})
}

func TestFilterNilAnalyzer(t *testing.T) {
	const src = `//go:directives own ` + thisPath + `
//go:directives "bad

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
	in := New(fset, []*ast.File{f}, []Decl{{[]string{"ini"}, thisPath}})

	// //go:directives lines and decls are ignored, and so are their errors.
	out := in.Filter(nil, "def")

	got := describe(fset, []*ast.File{f}, out)
	want := []string{"a.go:10:1 *ast.FuncDecl def:a3() def:a4(x)"}
	if !slices.Equal(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(in.Errors()) != 1 || out.Errors() != nil {
		t.Errorf("errors: base %v, filtered %v; want 1 and none", in.Errors(), out.Errors())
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
	in := New(fset, []*ast.File{f}, nil)

	var got []string
	for d := range in.All() {
		got = append(got, fmt.Sprintf("%s %s:%s", fset.Position(d.Slash), d.Tool, d.Name))
	}
	if got := in.Len(); got != 4 {
		t.Errorf("Len = %d, want 4", got)
	}
	if got := in.Filter(nil, "def").Len(); got != 1 {
		t.Errorf("filtered Len = %d, want 1", got)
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
// //go:directives in testdata/src/a selects the chk prefix.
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
	in := New(fset, []*ast.File{f}, nil)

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
	in := New(fset, []*ast.File{f}, nil)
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
	in := New(fset, files, nil)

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

func TestParseArgExpr(t *testing.T) {
	const src = `package p

//dbc:require x > lim && y != nil // trailing
//chk:guard a.mu mu
//dbc:require x > )
//chk:guard "a.mu"
func F() {}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "a.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	ds := New(fset, []*ast.File{f}, nil).ForNode(f.Decls[0])
	pos := func(p token.Pos) string { return fset.Position(p).String() }

	for _, test := range []struct {
		d       int    // index in ds
		arg     int    // index of argument for ParseArgExpr, or -1 for ParseArgsExpr
		want    string // expression and position of its first and last identifiers
		wantErr string // error and its position
	}{
		{0, -1, "x > lim && y != nil a.go:3:15 a.go:3:31", ""},
		{1, -1, "", "a.go:4:18: expected 'EOF', found mu"},
		{1, 0, "a.mu a.go:4:13 a.go:4:15", ""},
		{1, 1, "mu a.go:4:18 a.go:4:18", ""}, // not the mu in a.mu
		{2, -1, "", "a.go:5:19: expected operand, found ')'"},
		{3, 0, "a.mu a.go:6:13 a.go:6:15", ""}, // one less: the position of the quote
	} {
		d := ds[test.d]
		var e ast.Expr
		var err error
		if test.arg < 0 {
			e, err = ParseArgsExpr(d)
		} else {
			args, aerr := d.ParseArgs()
			if aerr != nil {
				t.Fatal(aerr)
			}
			e, err = ParseArgExpr(args[test.arg])
		}
		name := fmt.Sprintf("%s [%d]", d.Args, test.arg)
		if err != nil {
			var perr *ParseError
			if !errors.As(err, &perr) {
				t.Fatalf("%s: error %v is not a *ParseError", name, err)
			}
			if got := pos(perr.Pos) + ": " + perr.Msg; got != test.wantErr {
				t.Errorf("%s: error %q, want %q", name, got, test.wantErr)
			}
			continue
		}
		if test.wantErr != "" {
			t.Errorf("%s: got no error, want %q", name, test.wantErr)
			continue
		}
		var ids []*ast.Ident
		ast.Inspect(e, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				ids = append(ids, id)
			}
			return true
		})
		got := fmt.Sprintf("%s %s %s", types.ExprString(e), pos(ids[0].Pos()), pos(ids[len(ids)-1].Pos()))
		if got != test.want {
			t.Errorf("%s: got %q, want %q", name, got, test.want)
		}
	}
}

const checkSrc = `package p

import "sync"

var lim = 3

//dbc:require x > lim && y != nil
//dbc:ensure r >= 0
//dbc:require nosuch > 0
func F[T any](x int, y *T) (r int) {
	//dbc:invariant i < x && v > 0
	for i, v := range []int{1} {
		_, _ = i, v
	}
	//dbc:pre z == 0
	z := 0
	//dbc:post z == 1
	z++
	_ = func(q string) {} //dbc:lit q != ""
	return z
}

//dbc:none x
func NoBody(x int)

//dbc:tp len([]E{}) == 0
type S[E any] []E

type inner struct{ imu sync.Mutex }

type T struct {
	inner
	mu sync.Mutex
	//chk:guard mu
	a int
	//chk:guard imu
	b int
	//chk:guard global.mu
	c int
	//chk:guard mu.nosuch
	d int
	//chk:guard global
	e int
	//chk:guard sync.Mutex{}
	f int
}

var global T
`

// checkPass type-checks checkSrc and returns a Pass for it.
func checkPass(t *testing.T) (*analysis.Pass, *ast.File) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "a.go", checkSrc, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Scopes: map[ast.Node]*types.Scope{}}
	pkg, err := (&types.Config{Importer: importer.Default()}).Check("p", fset, []*ast.File{f}, info)
	if err != nil {
		t.Fatal(err)
	}
	return &analysis.Pass{Fset: fset, Files: []*ast.File{f}, Pkg: pkg, TypesInfo: info}, f
}

func TestCheckExpr(t *testing.T) {
	pass, f := checkPass(t)
	in := New(pass.Fset, pass.Files, nil)
	var got []string
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		if _, ok := n.(*ast.Field); ok {
			return true
		}
		for _, d := range in.ForNode(n) {
			if d.Tool != "dbc" {
				continue
			}
			e, err := ParseArgsExpr(d)
			if err != nil {
				t.Fatal(err)
			}
			info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}}
			var res string
			if err := CheckExpr(pass, n, e, info); err != nil {
				res = err.Error()
			} else {
				res = "ok " + info.Types[e].Type.String()
			}
			got = append(got, fmt.Sprintf("%T %s: %s", n, d.Name, res))
		}
		return true
	})
	want := []string{
		"*ast.FuncDecl require: ok untyped bool",
		"*ast.FuncDecl ensure: ok untyped bool",
		"*ast.FuncDecl require: a.go:9:15: undefined: nosuch",
		"*ast.RangeStmt invariant: ok untyped bool",
		"*ast.AssignStmt pre: ok untyped bool",
		"*ast.IncDecStmt post: ok untyped bool",
		// The comment map associates the directive with the statement,
		// not the function literal. See below.
		"*ast.AssignStmt lit: a.go:19:34: undefined: q",
		"*ast.FuncDecl none: function NoBody has no body",
		"*ast.GenDecl tp: ok untyped bool",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// With the function literal itself, q is in scope.
	var lit *ast.FuncLit
	ast.Inspect(f, func(n ast.Node) bool {
		if l, ok := n.(*ast.FuncLit); ok {
			lit = l
		}
		return lit == nil
	})
	d := in.ForLine(lit.Pos())[0]
	e, err := ParseArgsExpr(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckExpr(pass, lit, e, nil); err != nil {
		t.Errorf("FuncLit: %v", err)
	}
	// A struct field is not supported.
	if err := CheckExpr(pass, &ast.Field{}, e, nil); err == nil {
		t.Error("Field: got nil, want error")
	}
}

func TestCheckFieldExpr(t *testing.T) {
	pass, f := checkPass(t)
	in := New(pass.Fset, pass.Files, nil)
	var got []string
	ast.Inspect(f, func(n ast.Node) bool {
		st, ok := n.(*ast.StructType)
		if !ok {
			return true
		}
		for _, field := range st.Fields.List {
			for _, d := range in.ForNode(field) {
				e, err := ParseArgsExpr(d)
				if err != nil {
					t.Fatal(err)
				}
				info := &types.Info{Uses: map[*ast.Ident]types.Object{}}
				obj, err := CheckFieldExpr(pass, st, e, info)
				res := fmt.Sprint(err)
				if err == nil {
					res = fmt.Sprintf("%v (%d uses)", obj, len(info.Uses))
				}
				got = append(got, fmt.Sprintf("%s %s: %s", field.Names[0], d.Args, res))
			}
		}
		return true
	})
	want := []string{
		"a mu: field mu sync.Mutex (1 uses)",
		"b imu: field imu sync.Mutex (1 uses)",
		"c global.mu: field mu sync.Mutex (2 uses)",
		"d mu.nosuch: a.go:40:17: nosuch undefined (type sync.Mutex has no field or method nosuch)",
		"e global: var p.global p.T (1 uses)",
		"f sync.Mutex{}: <nil> (2 uses)",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestNode(t *testing.T) {
	const src = `package p

//chk:a
//def:b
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
	in := New(fset, []*ast.File{f}, nil)
	// Node is the inverse of ForNode.
	for d := range in.All() {
		n := in.Node(d)
		if n == nil || !slices.Contains(in.ForNode(n), d) {
			t.Errorf("%s:%s: Node = %T, which does not have the directive", d.Tool, d.Name, n)
		}
	}
	var got []string
	for d := range in.All() {
		got = append(got, fmt.Sprintf("%s %T", d.Name, in.Node(d)))
	}
	if want := []string{"a *ast.FuncDecl", "b *ast.FuncDecl", "x *ast.Field"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	// A filtered Inspector has only its own directives.
	out := in.Filter(nil, "def")
	for d := range in.All() {
		if n := out.Node(d); (n != nil) != (d.Tool == "def") {
			t.Errorf("filtered: Node(%s:%s) = %T", d.Tool, d.Name, n)
		}
	}
	if n := in.Node(ast.Directive{}); n != nil {
		t.Errorf("Node of zero Directive = %T, want nil", n)
	}
}

func TestFilterPath(t *testing.T) {
	const src = `//go:directives sc honnef.co/go/tools
//go:directives bad
//go:directives x honnef.co/go/tools/more

package p

//lint:ignore SA1 reason
//sc:ignore SA2 reason
//sc:Bad
//x:other
func A() {}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "a.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	files := []*ast.File{f}
	names := func(in *Inspector) []string {
		var s []string
		for d := range in.All() {
			s = append(s, d.Tool+":"+d.Name)
		}
		return s
	}
	in := New(fset, files, nil)

	// The //go:directives for the path selects sc; matching is exact,
	// so x (declared for a longer path) is not selected.
	out := in.FilterPath("honnef.co/go/tools", "lint")
	if got, want := names(out), []string{"sc:ignore"}; !slices.Equal(got, want) {
		t.Errorf("FilterPath: got %v, want %v", got, want)
	}
	if got, want := errStrings(out), []string{`a.go:9: malformed directive "//sc:Bad"`}; !slices.Equal(got, want) {
		t.Errorf("FilterPath errors: got %q, want %q", got, want)
	}

	// Another path gets the default prefix.
	if got, want := names(in.FilterPath("example.com/other", "lint")), []string{"lint:ignore"}; !slices.Equal(got, want) {
		t.Errorf("other path: got %v, want %v", got, want)
	}

	// "" ignores //go:directives lines, like Filter(nil, ...).
	if got, want := names(in.FilterPath("", "sc")), names(in.Filter(nil, "sc")); !slices.Equal(got, want) {
		t.Errorf(`FilterPath(""): got %v, want %v`, got, want)
	}

	// Decls passed to New apply when a file has no //go:directives for the path.
	g, err := parser.ParseFile(fset, "b.go", "package p\n\n//lint:a\n//dc:b\nvar V int\n", parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	in = New(fset, []*ast.File{g}, []Decl{{[]string{"dc"}, "honnef.co/go/tools"}})
	if got, want := names(in.FilterPath("honnef.co/go/tools", "lint")), []string{"dc:b"}; !slices.Equal(got, want) {
		t.Errorf("decls: got %v, want %v", got, want)
	}
}

func TestAnalyzerRunDespiteErrors(t *testing.T) {
	if !Analyzer.RunDespiteErrors {
		t.Error("Analyzer.RunDespiteErrors is false")
	}
}

func TestFilterPathNames(t *testing.T) {
	const src = `//go:directives cl example.com/tool

package p

//cl:guard mu
//cl:gaurd mu
//cl:Bad
//other:x
var V int

//cl:read
var W int
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "a.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	in := New(fset, []*ast.File{f}, nil)
	for _, path := range []string{"example.com/tool", ""} {
		prefix := "lint"
		if path == "" {
			prefix = "cl"
		}
		out := in.FilterPath(path, prefix, "guard", "read")
		var got []string
		for d := range out.All() {
			got = append(got, d.Name)
		}
		if want := []string{"guard", "read"}; !slices.Equal(got, want) {
			t.Errorf("%q: directives: got %v, want %v", path, got, want)
		}
		wantErrs := []string{
			"a.go:6: unknown directive //cl:gaurd",
			`a.go:7: malformed directive "//cl:Bad"`,
		}
		if got := errStrings(out); !slices.Equal(got, wantErrs) {
			t.Errorf("%q: errors: got %q, want %q", path, got, wantErrs)
		}
	}
	// No names: every name is valid.
	if n := in.FilterPath("example.com/tool", "lint").Len(); n != 3 {
		t.Errorf("no names: got %d directives, want 3", n)
	}
}

func TestErrorEnd(t *testing.T) {
	const src = "//go:directives Bad x\n\npackage p\n\n//chk:Bad stuff\n//chk:nope arg\nvar V int\n"
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "a.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	text := func(e *Error) string {
		return src[fset.Position(e.Pos).Offset:fset.Position(e.End).Offset]
	}
	var got []string
	for _, e := range New(fset, []*ast.File{f}, nil).FilterPath("", "chk", "yes").Errors() {
		got = append(got, text(e))
	}
	for _, e := range New(fset, []*ast.File{f}, nil).Errors() {
		got = append(got, text(e))
	}
	want := []string{"//chk:Bad stuff", "//chk:nope arg", "//go:directives Bad x", "//chk:Bad stuff"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

const methodSrc = `package p

import "strings"

const max = 10

var _ = strings.ToUpper // the directives do not use the import

type impl struct{ priv int }

func (*impl) Read([]byte, int) (int, error) { return 0, nil }

type Reader interface {
	//dbc:require n <= len(p) && n < max
	//dbc:ensure k >= 0 && err == nil
	//dbc:require strings.HasPrefix(string(p), "x")
	//dbc:require recv.(*impl).priv > 0
	//dbc:require recv != nil
	//dbc:require nosuch > 0
	Read(p []byte, n int) (k int, err error)
}

type Buf[T comparable] interface {
	//dbc:require x != *new(T) && recv.Get() == x
	Put(x T)
	Get() T
}

type R interface {
	//dbc:require recv == 1
	M(recv int)
}

func F(a int) {
	before := 1
	type L interface {
		//dbc:require x < a+before
		//dbc:require x < after
		M(x int)
	}
	after := 2
	_, _, _ = before, after, L(nil)
}
`

func TestCheckMethodExpr(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "a.go", methodSrc, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	tinfo := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Scopes: map[ast.Node]*types.Scope{}}
	pkg, err := (&types.Config{Importer: importer.Default()}).Check("p", fset, []*ast.File{f}, tinfo)
	if err != nil {
		t.Fatal(err)
	}
	pass := &analysis.Pass{Fset: fset, Files: []*ast.File{f}, Pkg: pkg, TypesInfo: tinfo}
	in := New(fset, pass.Files, nil)
	defined := make(map[types.Object]bool)
	for _, obj := range tinfo.Defs {
		defined[obj] = true
	}
	var got []string
	ast.Inspect(f, func(n ast.Node) bool {
		it, ok := n.(*ast.InterfaceType)
		if !ok {
			return true
		}
		for _, m := range it.Methods.List {
			for _, d := range in.ForNode(m) {
				e, err := ParseArgsExpr(d)
				if err != nil {
					t.Fatal(err)
				}
				info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Uses: map[*ast.Ident]types.Object{}}
				res := "ok"
				if err := CheckMethodExpr(pass, m, "recv", e, info); err != nil {
					res = err.Error()
				}
				got = append(got, fmt.Sprintf("%s: %s", d.Args, res))
				// Objects other than the receiver and package names are those of the package.
				for id, obj := range info.Uses {
					if _, ok := obj.(*types.PkgName); ok || obj.Name() == "recv" || obj.Parent() == types.Universe {
						continue
					}
					if obj.Pkg() != pkg {
						continue // e.g. strings.HasPrefix
					}
					// A method of the instantiated receiver is an instance.
					if fn, ok := obj.(*types.Func); ok {
						obj = fn.Origin()
					}
					if !defined[obj] {
						t.Errorf("%s: %s is not an object of the package", d.Args, id.Name)
					}
				}
			}
		}
		return true
	})
	want := []string{
		"n <= len(p) && n < max: ok",
		"k >= 0 && err == nil: ok",
		`strings.HasPrefix(string(p), "x"): ok`,
		"recv.(*impl).priv > 0: ok",
		"recv != nil: ok",
		"nosuch > 0: a.go:19:16: undefined: nosuch",
		"x != *new(T) && recv.Get() == x: ok",
		"recv == 1: ok", // the parameter hides the receiver
		"x < a+before: ok",
		"x < after: a.go:38:21: undefined: after",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// Without a receiver name, recv is undefined.
	m := f.Decls[5].(*ast.GenDecl).Specs[0].(*ast.TypeSpec).Type.(*ast.InterfaceType).Methods.List[0]
	e, _ := parser.ParseExpr("recv != nil")
	if err := CheckMethodExpr(pass, m, "", e, nil); err == nil || !strings.Contains(err.Error(), "undefined: recv") {
		t.Errorf(`recv "": got %v, want undefined: recv`, err)
	}
	// Not a method.
	if err := CheckMethodExpr(pass, &ast.Field{Type: &ast.Ident{Name: "int"}}, "", e, nil); err == nil {
		t.Error("non-method: got nil, want error")
	}
}

func TestPackageDirectives(t *testing.T) {
	files := map[string]string{
		// x has two prefixes; it shares sh with y. unused is unused.
		"a.go": "//go:directives sh x2 unused example.com/x\n//go:directives off example.com/z\n\npackage p\n\n//sh:a\nfunc A() {}\n",
		// Repeating a line with the same prefixes is not a conflict;
		// different prefixes are. A malformed directive uses its prefix.
		"b.go": "//go:directives x2 unused sh example.com/x\n//go:directives sh bad example.com/y\n//go:directives other example.com/x\n\npackage p\n\n//x2:b\n//bad:Upper\n//off:b\nfunc B() {}\n",
		"c.go": "//go:directives bad sh example.com/y\n\npackage p\n\n//sh:c\n//x2:c\n//other:c\nfunc C() {}\n",
		// A line with no prefixes is an error.
		"d.go": "//go:directives example.com/w\n\npackage p\n\n//def:d\n",
	}
	fset := token.NewFileSet()
	var astFiles []*ast.File
	for _, name := range slices.Sorted(maps.Keys(files)) {
		f, err := parser.ParseFile(fset, name, files[name], parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		astFiles = append(astFiles, f)
	}
	// Decls passed to New for a path are replaced by the package's line.
	// A Decl with no prefixes has no effect.
	in := New(fset, astFiles, []Decl{{[]string{"other"}, "example.com/x"}, {[]string{"def"}, "example.com/w"}, {nil, "example.com/v"}})
	tools := func(in *Inspector) []string {
		var s []string
		for d := range in.All() {
			s = append(s, d.Tool+":"+d.Name)
		}
		return s
	}
	for _, tc := range []struct {
		path string
		want []string
	}{
		{"example.com/x", []string{"sh:a", "x2:b", "sh:c", "x2:c"}},
		{"example.com/y", []string{"sh:a", "sh:c"}},
		{"example.com/z", []string{"off:b"}},
		{"example.com/w", []string{"def:d"}},    // from the Decls
		{"example.com/v", []string{"def:d"}},    // the default
		{"example.com/none", []string{"def:d"}}, // the default
	} {
		if got := tools(in.FilterPath(tc.path, "def")); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.path, got, tc.want)
		}
	}
	want := []string{
		`a.go:1: //go:directives declares prefix "unused", which no directive in the package uses`,
		`b.go:3: //go:directives for example.com/x conflicts with the one at a.go:1:1`,
	}
	if got := errStrings(in.FilterPath("example.com/x", "def")); !slices.Equal(got, want) {
		t.Errorf("x errors: got %q, want %q", got, want)
	}
	want = []string{`b.go:8: malformed directive "//bad:Upper"`}
	if got := errStrings(in.FilterPath("example.com/y", "def")); !slices.Equal(got, want) {
		t.Errorf("y errors: got %q, want %q", got, want)
	}
	want = []string{`d.go:1: invalid //go:directives: want //go:directives PREFIX... PATH`}
	if got := errStrings(in.FilterPath("example.com/w", "def")); !slices.Equal(got, want) {
		t.Errorf("w errors: got %q, want %q", got, want)
	}
}
