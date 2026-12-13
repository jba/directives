// Package directives provides access to the directives in Go source files.
//
// Directives are line comments of the form "//tool:name args", as defined by
// [ast.ParseDirective].
package directives

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"iter"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"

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

// An Inspector holds the directives of a set of files.
type Inspector struct {
	fset  *token.FileSet
	files []*ast.File
	dirs  []ast.Directive // sorted by position
	decls []Decl          // passed to New
	errs  []error         // sorted by position; see Errors

	mu    sync.Mutex
	nodes map[ast.Node][]ast.Directive // built by the first call to ForNode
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
// New records an error for each of the following:
//   - A line comment that begins with "//tool:", where tool is a valid tool
//     name, but that is not a valid directive. For example, "//tool:" alone,
//     "//tool: name" and "//tool:Name" are malformed. A malformed directive
//     is not otherwise part of the Inspector.
//   - A //go:directive that does not precede the package clause, or that
//     does not have the form described at [Inspector.Filter].
//
// See [Inspector.Errors].
func New(pass *analysis.Pass, decls []Decl) *Inspector {
	in := &Inspector{fset: pass.Fset, files: pass.Files, decls: slices.Clone(decls)}
	for _, f := range pass.Files {
		for _, g := range f.Comments {
			for _, c := range g.List {
				d, ok := ast.ParseDirective(c.Slash, c.Text)
				if !ok {
					if tool, ok := malformedTool(c.Text); ok {
						in.addError(&directiveError{pos: c.Slash, tool: tool, msg: fmt.Sprintf("malformed directive %q", c.Text)})
					}
					continue
				}
				in.dirs = append(in.dirs, d)
				if d.Tool == "go" && d.Name == "directive" {
					in.checkGoDirective(d, c.Slash < f.Package)
				}
			}
		}
	}
	// Each file's comments are in order, but the files need not be.
	slices.SortFunc(in.dirs, byPos)
	in.sortErrors()
	return in
}

// checkGoDirective records an error if the //go:directive d is invalid.
// File-level directives precede the package clause.
func (in *Inspector) checkGoDirective(d ast.Directive, fileLevel bool) {
	args, err := d.ParseArgs()
	de := &directiveError{pos: d.Slash}
	if err == nil && len(args) >= 2 {
		de.path = args[1].Arg
	}
	switch {
	case !fileLevel:
		de.msg = "//go:directive must precede the package clause"
	case err != nil:
		de.msg = fmt.Sprintf("invalid //go:directive: %v", err)
	case len(args) != 2 || !validTool(args[0].Arg):
		de.msg = "invalid //go:directive: want //go:directive PREFIX PATH"
	default:
		return
	}
	in.addError(de)
}

// goDirectivePrefix returns the PREFIX of d, a //go:directive before the
// package clause, if d is valid and its PATH is path.
func goDirectivePrefix(d ast.Directive, path string) (string, bool) {
	if d.Tool != "go" || d.Name != "directive" {
		return "", false
	}
	args, err := d.ParseArgs()
	if err != nil || len(args) != 2 || !validTool(args[0].Arg) || args[1].Arg != path {
		return "", false
	}
	return args[0].Arg, true
}

// A directiveError is an error in a directive comment.
type directiveError struct {
	posn token.Position // of the comment
	pos  token.Pos      // of the comment
	tool string         // tool of a malformed directive
	path string         // PATH argument of an invalid //go:directive, if known
	msg  string
}

func (e *directiveError) Error() string {
	return fmt.Sprintf("%s:%d: %s", e.posn.Filename, e.posn.Line, e.msg)
}

// addError records e, setting its file position.
func (in *Inspector) addError(e *directiveError) {
	e.posn = in.fset.Position(e.pos)
	in.errs = append(in.errs, e)
}

// sortErrors sorts in.errs by position.
func (in *Inspector) sortErrors() {
	slices.SortStableFunc(in.errs, func(a, b error) int {
		return cmp.Compare(a.(*directiveError).pos, b.(*directiveError).pos)
	})
}

// Errors returns the errors found in in's files, in position order.
// Each error message begins with the file and line of the comment
// containing the error.
// The caller must not modify the result.
//
// The errors of an Inspector returned by [New] are described there.
// The errors of an Inspector returned by [Inspector.Filter] are those
// meant for its analyzer: those for malformed directives whose tool is
// one of the analyzer's prefixes in the file, and those for invalid
// //go:directive lines whose PATH matches the analyzer.
func (in *Inspector) Errors() []error {
	return in.errs
}

func byPos(a, b ast.Directive) int { return cmp.Compare(a.Slash, b.Slash) }

// ForNode returns the directives associated with n, in source order.
// Directives are associated with nodes as comments are by [ast.NewCommentMap].
// The caller must not modify the result.
//
// The first call to ForNode builds the association for all of in's files.
func (in *Inspector) ForNode(n ast.Node) []ast.Directive {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.nodes == nil {
		in.nodes = in.associate()
	}
	return in.nodes[n]
}

// associate returns a map from each node to its directives in in.dirs.
func (in *Inspector) associate() map[ast.Node][]ast.Directive {
	m := make(map[ast.Node][]ast.Directive)
	if len(in.dirs) == 0 {
		return m
	}
	bySlash := make(map[token.Pos]ast.Directive, len(in.dirs))
	for _, d := range in.dirs {
		bySlash[d.Slash] = d
	}
	for _, f := range in.files {
		for node, groups := range ast.NewCommentMap(in.fset, f, f.Comments) {
			for _, g := range groups {
				for _, c := range g.List {
					if d, ok := bySlash[c.Slash]; ok {
						m[node] = append(m[node], d)
					}
				}
			}
		}
	}
	return m
}

// ForLine returns the directives on the line containing pos: those whose
// position (Slash) is on that line, in source order.
// The caller must not modify the result.
func (in *Inspector) ForLine(pos token.Pos) []ast.Directive {
	tf := in.fset.File(pos)
	if tf == nil {
		return nil
	}
	line := tf.Line(pos)
	start := tf.LineStart(line)
	end := token.Pos(tf.Base() + tf.Size() + 1) // past the end of the file
	if line < tf.LineCount() {
		end = tf.LineStart(line + 1)
	}
	return in.between(start, end)
}

// between returns the directives d with start <= d.Slash < end.
func (in *Inspector) between(start, end token.Pos) []ast.Directive {
	i, _ := slices.BinarySearchFunc(in.dirs, start, func(d ast.Directive, p token.Pos) int { return cmp.Compare(d.Slash, p) })
	j, _ := slices.BinarySearchFunc(in.dirs[i:], end, func(d ast.Directive, p token.Pos) int { return cmp.Compare(d.Slash, p) })
	if j == 0 {
		return nil
	}
	return in.dirs[i : i+j : i+j]
}

// All returns an iterator over all the directives of in, in position order.
func (in *Inspector) All() iter.Seq[ast.Directive] {
	return slices.Values(in.dirs)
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
// A //go:directive is file-level if it precedes the package clause.
// Invalid //go:directive lines are ignored (see [New] and [Inspector.Errors]).
//
// The import path of a's package is determined by reflection, from the
// symbol name of a.Run. If a.Run is defined in a different package from
// the one a is declared in (for example, if a is constructed by a function
// in another package), the result is that package's path.
func (in *Inspector) Filter(a *analysis.Analyzer, defaultPrefix string) *Inspector {
	out := &Inspector{fset: in.fset, files: in.files, decls: in.decls}
	if a == nil {
		for _, d := range in.dirs {
			if d.Tool == defaultPrefix {
				out.dirs = append(out.dirs, d)
			}
		}
		for _, err := range in.errs {
			if err.(*directiveError).tool == defaultPrefix {
				out.errs = append(out.errs, err)
			}
		}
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
	for _, f := range in.files {
		// The directives of f, and those before its package clause.
		fdirs := in.between(f.FileStart, f.FileEnd+1)
		ps := make(map[string]bool)
		for _, d := range in.between(f.FileStart, f.Package) {
			if p, ok := goDirectivePrefix(d, path); ok && path != "" {
				ps[p] = true
			}
		}
		if len(ps) == 0 {
			ps = initial
		}
		if len(ps) == 0 {
			ps = map[string]bool{defaultPrefix: true}
		}
		for _, d := range fdirs {
			if ps[d.Tool] {
				out.dirs = append(out.dirs, d)
			}
		}
		for _, err := range in.errs {
			e := err.(*directiveError)
			if f.FileStart <= e.pos && e.pos <= f.FileEnd &&
				(e.tool != "" && ps[e.tool] || e.path != "" && e.path == path) {
				out.errs = append(out.errs, err)
			}
		}
	}
	// The files need not be in position order.
	slices.SortFunc(out.dirs, byPos)
	out.sortErrors()
	return out
}

// ParseExpr parses arg, an argument of d, as a Go expression. If arg is
// empty, ParseExpr parses all of d.Args.
//
// The positions in the result are those of the source: arg must appear in
// d.Args, and its first occurrence is the one parsed. (So an argument
// unquoted by [ast.Directive.ParseArgs] cannot be parsed if its quoted
// form differs.) The result can be passed to [types.CheckExpr], whose
// errors will then refer to the directive's comment.
//
// If arg cannot be found or parsed, the error is a *ParseError.
func ParseExpr(d ast.Directive, arg string) (ast.Expr, error) {
	pos := d.ArgsPos
	if arg == "" {
		arg = d.Args
	} else {
		i := strings.Index(d.Args, arg)
		if i < 0 {
			return nil, &ParseError{d.ArgsPos, fmt.Sprintf("argument %q not found in directive", arg)}
		}
		pos += token.Pos(i)
	}
	if pos < 2 {
		return nil, &ParseError{pos, "directive has no position"}
	}
	// Parse in a FileSet whose next file begins at pos, so that the
	// positions in the result are those in d's FileSet.
	fset := token.NewFileSet()
	fset.AddFile("", -1, int(pos)-2)
	e, err := parser.ParseExprFrom(fset, "", arg, 0)
	if err != nil {
		perr := &ParseError{pos, err.Error()}
		if list, ok := err.(scanner.ErrorList); ok && len(list) > 0 {
			perr = &ParseError{pos + token.Pos(list[0].Pos.Offset), list[0].Msg}
		}
		return nil, perr
	}
	return e, nil
}

// A ParseError is an error returned by [ParseExpr].
type ParseError struct {
	Pos token.Pos // in the FileSet of the directive
	Msg string
}

func (e *ParseError) Error() string { return e.Msg }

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

// malformedTool reports whether c, which is not a valid directive,
// begins with "//tool:" for some valid tool name, and returns the tool.
func malformedTool(c string) (string, bool) {
	rest, ok := strings.CutPrefix(c, "//")
	if !ok {
		return "", false
	}
	tool, _, ok := strings.Cut(rest, ":")
	if !ok || !validTool(tool) {
		return "", false
	}
	return tool, true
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
