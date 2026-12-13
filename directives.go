// Package directives provides access to the directives in Go source files.
//
// Directives are line comments of the form "//tool:name args", as defined by
// [ast.ParseDirective].
package directives

import (
	"cmp"
	"go/ast"
	"go/token"
	"iter"
	"log"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/tools/go/analysis"
)

// Analyzer builds an [Inspector] for the directives of a package.
// Its result is of type *Inspector.
//
// The result is shared by all analyzers that require Analyzer.
// To select its own directives, an analyzer calls [Inspector.Filter],
// which returns a new Inspector.
var Analyzer = &analysis.Analyzer{
	Name:       "directives",
	Doc:        "build an Inspector for the directives of a package",
	URL:        "https://pkg.go.dev/github.com/jba/directives",
	Run:        func(pass *analysis.Pass) (any, error) { return New(pass, nil), nil },
	ResultType: reflect.TypeFor[*Inspector](),
}

// An Inspector holds the directives of a set of files, grouped by the node
// they apply to.
type Inspector struct {
	fset       *token.FileSet
	files      []*ast.File
	directives map[ast.Node][]ast.Directive
	lines      map[lineKey][]ast.Directive // see ForLine
	decls      []Decl // passed to New
}

// A Decl declares that directives with Prefix (as their tool) are meant
// for the analyzer whose package path is Path (see [Inspector.Filter]).
type Decl struct {
	Prefix string
	Path   string
}

// New returns an Inspector for the directives of all tools in the
// files of pass, which must have been parsed with [parser.ParseComments].
//
// The decls are the initial prefix declarations used by [Inspector.Filter]
// for every file. They may be nil.
//
// Directives are associated with nodes as comments are by [ast.NewCommentMap].
// Within each node's list, directives are in source order.
//
// A line comment that begins with "//tool:", where tool is a valid tool name,
// but that is not a valid directive, is malformed. For example, "//tool:"
// alone, "//tool: name" and "//tool:Name" are malformed. A malformed
// directive is included as a Directive with an empty Name, whose Args holds
// the text following the colon, without leading or trailing space.
func New(pass *analysis.Pass, decls []Decl) *Inspector {
	m := make(map[ast.Node][]ast.Directive)
	for _, f := range pass.Files {
		for node, groups := range ast.NewCommentMap(pass.Fset, f, f.Comments) {
			for _, g := range groups {
				for _, c := range g.List {
					d, ok := ast.ParseDirective(c.Slash, c.Text)
					if !ok {
						d, ok = parseMalformedDirective(c.Slash, c.Text)
					}
					if ok {
						m[node] = append(m[node], d)
					}
				}
			}
		}
	}
	in := &Inspector{fset: pass.Fset, files: pass.Files, directives: m, decls: slices.Clone(decls)}
	in.indexLines()
	return in
}

// ForNode returns the directives associated with n, in source order.
// The caller must not modify the result.
func (in *Inspector) ForNode(n ast.Node) []ast.Directive {
	return in.directives[n]
}

// ForLine returns the directives that apply to the line containing pos,
// in source order. A directive applies to the line on which the node it
// is associated with begins. So a directive in a comment on the line
// before a statement, or in a trailing comment on the statement's
// first line, applies to the statement's first line.
// The caller must not modify the result.
//
// ForLine is useful for directives that suppress or adjust diagnostics,
// whose positions need not be those of the nodes the directives are
// associated with.
func (in *Inspector) ForLine(pos token.Pos) []ast.Directive {
	if tf := in.fset.File(pos); tf != nil {
		return in.lines[lineKey{tf, tf.Line(pos)}]
	}
	return nil
}

// A lineKey identifies a line of a file.
type lineKey struct {
	file *token.File
	line int
}

// indexLines builds in.lines from in.directives.
func (in *Inspector) indexLines() {
	in.lines = make(map[lineKey][]ast.Directive)
	for node, ds := range in.directives {
		tf := in.fset.File(node.Pos())
		if tf == nil {
			continue
		}
		k := lineKey{tf, tf.Line(node.Pos())}
		in.lines[k] = append(in.lines[k], ds...)
	}
	// Nodes beginning on the same line (such as a statement and an
	// expression within it) were visited in map order.
	for _, ds := range in.lines {
		slices.SortStableFunc(ds, func(a, b ast.Directive) int { return cmp.Compare(a.Slash, b.Slash) })
	}
}

// All returns an iterator over all the directives of in, with the nodes they
// are associated with, in unspecified order.
func (in *Inspector) All() iter.Seq2[ast.Node, ast.Directive] {
	return func(yield func(ast.Node, ast.Directive) bool) {
		for node, ds := range in.directives {
			for _, d := range ds {
				if !yield(node, d) {
					return
				}
			}
		}
	}
}

// parseMalformedDirective reports whether c, which is not a valid
// directive, begins with "//tool:" for some valid tool name.
// If so, it returns a Directive with an empty Name.
func parseMalformedDirective(pos token.Pos, c string) (ast.Directive, bool) {
	rest, ok := strings.CutPrefix(c, "//")
	if !ok {
		return ast.Directive{}, false
	}
	tool, rest, ok := strings.Cut(rest, ":")
	if !ok || tool == "" || !validTool(tool) {
		return ast.Directive{}, false
	}
	args := strings.TrimLeftFunc(rest, unicode.IsSpace)
	argsPos := pos + token.Pos(len(c)-len(args))
	args = strings.TrimRightFunc(args, unicode.IsSpace)
	return ast.Directive{Tool: tool, Args: args, Slash: pos, ArgsPos: argsPos}, true
}

// validTool reports whether tool is a valid directive tool name.
// (It is the same rule as ast.ParseDirective's.)
func validTool(tool string) bool {
	if tool == "" {
		return false
	}
	for i := range len(tool) {
		if b := tool[i]; !('a' <= b && b <= 'z' || '0' <= b && b <= '9') {
			return false
		}
	}
	return true
}

// Filter returns an Inspector holding the subset of in's directives that are
// meant for analyzer a.
//
// A file declares the directive prefixes (tools) of an analyzer with
// file-level directives of the form
//
//	//go:directive PREFIX PATH
//
// where PATH is the import path of the package declaring the analyzer
// (see below). For each file, Filter selects a set of prefixes and keeps the
// directives whose Tool is in the set:
//
//   - If the file has a //go:directive whose PATH matches a, the set is
//     the PREFIXes of those lines.
//   - Otherwise, if declarations passed to [New] have a Path that
//     matches a, the set is their Prefixes.
//   - Otherwise, the set is {defaultPrefix}.
//
// So the declarations passed to New are the initial set for every file,
// overridden in a file by its //go:directive lines for a.
//
// If a is nil, the set is {defaultPrefix} for every file: //go:directive
// lines and the declarations passed to New are ignored.
//
// It is an error to call Filter on an Inspector returned by Filter.
//
// A //go:directive is file-level if it is associated with the *ast.File
// (see [ast.NewCommentMap]), as is a comment before the package clause.
// A //go:directive that does not have two arguments, or whose PREFIX is not a
// valid tool name, is logged and ignored.
//
// The import path of a's package is determined by reflection, from the
// symbol name of a.Run. If a.Run is defined in a different package from
// the one a is declared in (for example, if a is constructed by a function
// in another package), the result is that package's path.
func (in *Inspector) Filter(a *analysis.Analyzer, defaultPrefix string) *Inspector {
	out := &Inspector{
		fset:       in.fset,
		files:      in.files,
		directives: make(map[ast.Node][]ast.Directive),
		decls:      in.decls,
	}
	if a == nil {
		keep := map[string]bool{defaultPrefix: true}
		for node, ds := range in.directives {
			out.add(node, ds, keep)
		}
		out.indexLines()
		return out
	}
	path := analyzerPkgPath(a)
	// The prefixes declared to New.
	initial := make(map[string]bool)
	for _, d := range in.decls {
		if path != "" && d.Path == path {
			initial[d.Prefix] = true
		}
	}
	// The prefixes selected for each file.
	prefixes := make(map[*ast.File]map[string]bool)
	for _, f := range in.files {
		ps := make(map[string]bool)
		for _, d := range in.directives[f] {
			if d.Tool != "go" || d.Name != "directive" {
				continue
			}
			args, err := d.ParseArgs()
			if err != nil {
				log.Printf("%s: invalid //go:directive: %v", in.fset.Position(d.Slash), err)
				continue
			}
			if len(args) != 2 || !validTool(args[0].Arg) {
				log.Printf("%s: invalid //go:directive: want //go:directive PREFIX PATH", in.fset.Position(d.Slash))
				continue
			}
			if path != "" && args[1].Arg == path {
				ps[args[0].Arg] = true
			}
		}
		if len(ps) == 0 {
			ps = initial
		}
		if len(ps) == 0 {
			ps = map[string]bool{defaultPrefix: true}
		}
		prefixes[f] = ps
	}
	for node, ds := range in.directives {
		out.add(node, ds, prefixes[in.fileOf(node)])
	}
	out.indexLines()
	return out
}

// add records the directives of ds whose Tool is in keep as those of node.
func (in *Inspector) add(node ast.Node, ds []ast.Directive, keep map[string]bool) {
	var kept []ast.Directive
	for _, d := range ds {
		if keep[d.Tool] {
			kept = append(kept, d)
		}
	}
	if kept != nil {
		in.directives[node] = kept
	}
}

// fileOf returns the file of in containing n, or nil.
func (in *Inspector) fileOf(n ast.Node) *ast.File {
	if f, ok := n.(*ast.File); ok {
		return f
	}
	for _, f := range in.files {
		if f.FileStart <= n.Pos() && n.Pos() <= f.FileEnd {
			return f
		}
	}
	return nil
}

// analyzerPkgPath returns the import path of the package defining a.Run,
// or "" if it cannot be determined.
func analyzerPkgPath(a *analysis.Analyzer) string {
	if a == nil || a.Run == nil {
		return ""
	}
	fn := runtime.FuncForPC(reflect.ValueOf(a.Run).Pointer())
	if fn == nil {
		return ""
	}
	return funcPkgPath(fn.Name())
}

// funcPkgPath returns the package path part of a function's symbol name,
// such as "example.com/a/b.run", "example.com/a/b.(*T).run", or
// "example.com/a/b.init.func1".
//
// The package path ends at the first dot after the last slash. In symbol
// names, dots in the last element of the package path are escaped as
// "%2e" (for example, "gopkg.in/yaml%2ev3.f"), so this is unambiguous.
func funcPkgPath(name string) string {
	i := strings.LastIndexByte(name, '/') + 1
	j := strings.IndexByte(name[i:], '.')
	if j < 0 {
		return ""
	}
	return name[:i] + strings.ReplaceAll(name[i:i+j], "%2e", ".")
}
