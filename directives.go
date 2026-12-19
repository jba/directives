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
	"go/types"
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
	Run:        func(pass *analysis.Pass) (any, error) { return New(pass.Fset, pass.Files, nil), nil },
	ResultType: reflect.TypeFor[*Inspector](),
	// Directives do not depend on type information.
	RunDespiteErrors: true,
}

// An Inspector holds the directives of a set of files.
type Inspector struct {
	fset  *token.FileSet
	files []*ast.File
	dirs  []ast.Directive     // sorted by position
	decls map[string][]string // prefixes of each path, from the Decls passed to New
	pkg   map[string][]string // prefixes of each path, from //go:directives lines
	errs  []*Error            // sorted by position; see Errors

	// Built together by the first call to ForNode or Node.
	mu      sync.Mutex
	nodes   map[ast.Node][]ast.Directive // directives of each node
	dirNode map[token.Pos]ast.Node       // node of each directive, by Slash
}

// A Decl declares that the directives whose tool is one of Prefixes are
// meant for the tool identified by Path, and no others
// (see [Inspector.FilterPath]).
type Decl struct {
	Prefixes []string
	Path     string
}

// New returns an Inspector for the directives of all tools in files,
// which must have been parsed with [parser.ParseComments] into fset.
//
// The decls declare the prefixes of tools for [Inspector.FilterPath], for
// paths that the package's //go:directives lines do not mention. If several
// have the same Path, their Prefixes are combined. They may be nil.
//
// New records an error for each of the following:
//   - A line comment that begins with "//tool:", where tool is a valid tool
//     name, but that is not a valid directive. For example, "//tool:" alone,
//     "//tool: name" and "//tool:Name" are malformed. A malformed directive
//     is not otherwise part of the Inspector.
//   - A //go:directives line that does not precede the package clause, or
//     that does not have the form described at [Inspector.FilterPath].
//   - A //go:directives line with the same PATH as an earlier one in the
//     files (in the order given) but different prefixes. The earlier one
//     applies.
//   - A prefix of a //go:directives line that is not the tool of any
//     directive, well-formed or malformed, in the files.
//
// See [Inspector.Errors].
func New(fset *token.FileSet, files []*ast.File, decls []Decl) *Inspector {
	in := &Inspector{fset: fset, files: files, decls: make(map[string][]string), pkg: make(map[string][]string)}
	for _, d := range decls {
		ps := in.decls[d.Path]
		if ps == nil {
			ps = []string{} // a Decl may declare no prefixes
		}
		for _, p := range d.Prefixes {
			if !slices.Contains(ps, p) {
				ps = append(ps, p)
			}
		}
		in.decls[d.Path] = ps
	}
	for _, f := range files {
		for _, g := range f.Comments {
			for _, c := range g.List {
				d, ok := ast.ParseDirective(c.Slash, c.Text)
				if !ok {
					if tool, ok := malformedTool(c.Text); ok {
						in.addError(&Error{Pos: c.Slash, End: c.End(), Tool: tool, Msg: fmt.Sprintf("malformed directive %q", c.Text)})
					}
					continue
				}
				in.dirs = append(in.dirs, d)
				if isGoDirectives(d) {
					in.checkGoDirectives(d, c.Slash < f.Package)
				}
			}
		}
	}
	// Each file's comments are in order, but the files need not be.
	slices.SortFunc(in.dirs, byPos)
	in.packageDecls()
	in.sortErrors()
	return in
}

// packageDecls records the declarations of the valid //go:directives lines
// of in's files in in.pkg, and records errors for conflicting lines and
// unused prefixes.
func (in *Inspector) packageDecls() {
	used := make(map[string]bool) // tools of directives and malformed directives
	for _, d := range in.dirs {
		if !isGoDirectives(d) {
			used[d.Tool] = true
		}
	}
	for _, e := range in.errs {
		if e.Tool != "" {
			used[e.Tool] = true
		}
	}
	first := make(map[string]ast.Directive) // first line for each path
	for _, f := range in.files {
		for _, d := range in.between(f.FileStart, f.Package) {
			prefixes, path, ok := goDirectivesDecl(d)
			if !ok {
				continue
			}
			if prev, ok := first[path]; ok {
				if !sameSet(prefixes, in.pkg[path]) {
					in.addError(&Error{Pos: d.Slash, End: d.End(), Path: path,
						Msg: fmt.Sprintf("//go:directives for %s conflicts with the one at %s", path, in.fset.Position(prev.Slash))})
				}
				continue
			}
			first[path] = d
			in.pkg[path] = prefixes
			for _, p := range prefixes {
				if !used[p] {
					in.addError(&Error{Pos: d.Slash, End: d.End(), Path: path,
						Msg: fmt.Sprintf("//go:directives declares prefix %q, which no directive in the package uses", p)})
				}
			}
		}
	}
}

// sameSet reports whether a and b have the same elements.
func sameSet(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

func isGoDirectives(d ast.Directive) bool { return d.Tool == "go" && d.Name == "directives" }

// checkGoDirectives records an error if the //go:directives line d is
// invalid. It must precede the package clause.
func (in *Inspector) checkGoDirectives(d ast.Directive, fileLevel bool) {
	args, err := d.ParseArgs()
	de := &Error{Pos: d.Slash, End: d.End()}
	if err == nil && len(args) > 0 {
		de.Path = args[len(args)-1].Arg
	}
	_, _, valid := goDirectivesDecl(d)
	switch {
	case !fileLevel:
		de.Msg = "//go:directives must precede the package clause"
	case err != nil:
		de.Msg = fmt.Sprintf("invalid //go:directives: %v", err)
	case !valid:
		de.Msg = "invalid //go:directives: want //go:directives PREFIX... PATH"
	default:
		return
	}
	in.addError(de)
}

// goDirectivesDecl returns the prefixes and path of d if it is a valid
// //go:directives line.
func goDirectivesDecl(d ast.Directive) (prefixes []string, path string, ok bool) {
	if !isGoDirectives(d) {
		return nil, "", false
	}
	args, err := d.ParseArgs()
	if err != nil {
		return nil, "", false
	}
	strs := make([]string, len(args))
	for i, a := range args {
		strs[i] = a.Arg
	}
	return declArgs(strs)
}

// declArgs splits the arguments of a directives line, PREFIX... PATH,
// into the deduplicated prefixes and the path. It reports false if there
// is no path, the path is empty, or a prefix is not a valid tool name.
func declArgs(args []string) (prefixes []string, path string, ok bool) {
	if len(args) == 0 || args[len(args)-1] == "" {
		return nil, "", false
	}
	prefixes = []string{}
	for _, p := range args[:len(args)-1] {
		if !validTool(p) {
			return nil, "", false
		}
		if !slices.Contains(prefixes, p) {
			prefixes = append(prefixes, p)
		}
	}
	return prefixes, args[len(args)-1], true
}

// An Error is an error in a directive comment.
// The errors returned by [Inspector.Errors] are of type *Error.
type Error struct {
	Pos      token.Pos      // start of the comment
	End      token.Pos      // end of the comment
	Position token.Position // of the comment
	Tool     string         // tool of a malformed directive, or ""
	Path     string         // PATH of a //go:directives line in error, if known, or ""
	Msg      string
}

// Error returns the file and line of e's comment, followed by its message.
func (e *Error) Error() string {
	return fmt.Sprintf("%s:%d: %s", e.Position.Filename, e.Position.Line, e.Msg)
}

// addError records e, setting its file position.
func (in *Inspector) addError(e *Error) {
	e.Position = in.fset.Position(e.Pos)
	in.errs = append(in.errs, e)
}

// sortErrors sorts in.errs by position.
func (in *Inspector) sortErrors() {
	slices.SortStableFunc(in.errs, func(a, b *Error) int {
		return cmp.Compare(a.Pos, b.Pos)
	})
}

// Errors returns the errors found in in's files, in position order.
// The caller must not modify the result.
//
// The errors of an Inspector returned by [New] are described there.
// The errors of an Inspector returned by [Inspector.FilterPath] are those
// meant for its tool: those for malformed directives whose tool is
// one of the tool's prefixes, and those for invalid, conflicting or unused
// //go:directives lines whose PATH is the tool's path. The same holds for
// [Inspector.Filter]; if names were passed to FilterPath, they also include
// an error for each directive of the tool whose name is not one of them.
func (in *Inspector) Errors() []*Error {
	return in.errs
}

func byPos(a, b ast.Directive) int { return cmp.Compare(a.Slash, b.Slash) }

// ForNode returns the directives associated with n, in source order.
// Directives are associated with nodes as comments are by [ast.NewCommentMap].
// The caller must not modify the result.
//
// The first call to ForNode or [Inspector.Node] builds the association for
// all of in's files.
func (in *Inspector) ForNode(n ast.Node) []ast.Directive {
	in.associate()
	return in.nodes[n]
}

// Node returns the node that d is associated with, as by [Inspector.ForNode],
// or nil if d is not one of in's directives.
func (in *Inspector) Node(d ast.Directive) ast.Node {
	in.associate()
	return in.dirNode[d.Slash]
}

// associate builds in.nodes and in.dirNode, if they have not been built.
func (in *Inspector) associate() {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.nodes != nil {
		return
	}
	in.nodes = make(map[ast.Node][]ast.Directive)
	in.dirNode = make(map[token.Pos]ast.Node, len(in.dirs))
	if len(in.dirs) == 0 {
		return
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
						in.nodes[node] = append(in.nodes[node], d)
						in.dirNode[d.Slash] = node
					}
				}
			}
		}
	}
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

// Len returns the number of directives in in.
func (in *Inspector) Len() int { return len(in.dirs) }

// All returns an iterator over all the directives of in, in position order.
func (in *Inspector) All() iter.Seq[ast.Directive] {
	return slices.Values(in.dirs)
}

// Filter returns an Inspector holding the subset of in's directives that are
// meant for analyzer a. It is [Inspector.FilterPath] with the import path
// of the package declaring a, or with "" if a is nil.
//
// The import path of a's package is determined by reflection, from the
// symbol name of a.Run. If a.Run is defined in a different package from
// the one a is declared in (for example, if a is constructed by a function
// in another package), the result is that package's path.
func (in *Inspector) Filter(a *analysis.Analyzer, defaultPrefix string, names ...string) *Inspector {
	path := ""
	if a != nil {
		path = analyzerPkgPath(a)
	}
	return in.FilterPath(path, defaultPrefix, names...)
}

// FilterPath returns an Inspector holding the subset of in's directives that
// are meant for the tool identified by path.
//
// A package declares the directive prefixes (tools) of a tool with a line
// of the form
//
//	//go:directives PREFIX... PATH
//
// where PATH identifies the tool. By convention, it is the import path of
// the package declaring an analyzer, or, for prefixes shared by the
// analyzers of a module, the module path. The line must precede the package
// clause of a file, and applies to every file of the package. It
// establishes all the prefixes of the tool: FilterPath keeps exactly the
// directives whose Tool is one of the PREFIXes, in any file. With no
// PREFIX, it disables the tool's directives. Several tools may share a
// prefix. Lines in different files may repeat a PATH only with the same
// prefixes.
//
// If no //go:directives line mentions path, the declarations passed to [New]
// for path apply in the same way. If there are none, FilterPath keeps the
// directives whose Tool is defaultPrefix.
//
// If path is "", FilterPath keeps the directives whose Tool is
// defaultPrefix: //go:directives lines and the declarations passed to New
// are ignored.
//
// If names are given, they are the only valid directive names of the tool:
// a selected directive whose Name is not one of them is omitted from the
// result and recorded as an error, so that a misspelled directive is
// reported rather than ignored. If no names are given, every name is valid.
//
// It is an error to call FilterPath or [Inspector.Filter] on an Inspector
// returned by either.
//
// A //go:directives line that does not precede the package clause, that does
// not have the form above, or that conflicts with an earlier one, has no
// effect on the selection; [New] records it as an error (see
// [Inspector.Errors]), as it does a prefix that no directive in the package
// uses.
func (in *Inspector) FilterPath(path, defaultPrefix string, names ...string) *Inspector {
	out := &Inspector{fset: in.fset, files: in.files, decls: in.decls, pkg: in.pkg}
	// keep adds d to out if its name is valid, and records an error otherwise.
	keep := func(d ast.Directive) {
		if len(names) == 0 || slices.Contains(names, d.Name) {
			out.dirs = append(out.dirs, d)
			return
		}
		e := &Error{Pos: d.Slash, End: d.End(), Tool: d.Tool, Path: path,
			Msg: fmt.Sprintf("unknown directive //%s:%s", d.Tool, d.Name)}
		e.Position = in.fset.Position(e.Pos)
		out.errs = append(out.errs, e)
	}
	if path == "" {
		for _, d := range in.dirs {
			if d.Tool == defaultPrefix {
				keep(d)
			}
		}
		for _, e := range in.errs {
			if e.Tool == defaultPrefix {
				out.errs = append(out.errs, e)
			}
		}
		out.sortErrors()
		return out
	}
	// The prefixes declared for path: by the package, else by New's
	// caller, else the default.
	prefixes, ok := in.pkg[path]
	if !ok {
		prefixes, ok = in.decls[path]
	}
	if !ok {
		prefixes = []string{defaultPrefix}
	}
	ps := make(map[string]bool)
	for _, p := range prefixes {
		ps[p] = true
	}
	for _, d := range in.dirs {
		if ps[d.Tool] {
			keep(d)
		}
	}
	for _, e := range in.errs {
		if e.Tool != "" && ps[e.Tool] || e.Path != "" && e.Path == path {
			out.errs = append(out.errs, e)
		}
	}
	// The files need not be in position order.
	slices.SortFunc(out.dirs, byPos)
	out.sortErrors()
	return out
}

// ParseArgExpr parses arg, an argument returned by [ast.Directive.ParseArgs],
// as a Go expression.
//
// The positions in the result are those of the source, computed from
// arg.Pos. (For a quoted argument, arg.Pos is the position of the opening
// quote, so the positions are one less than in the source, and are not
// accurate if unquoting changed the text.) The result can be passed to
// [types.CheckExpr], whose errors will then refer to the directive's
// comment.
//
// If arg cannot be parsed, the error is a *ParseError.
func ParseArgExpr(arg ast.DirectiveArg) (ast.Expr, error) {
	pos := arg.Pos
	if pos < 2 {
		return nil, &ParseError{pos, "argument has no position"}
	}
	// Parse in a FileSet whose next file begins at pos, so that the
	// positions in the result are those in the directive's FileSet.
	fset := token.NewFileSet()
	fset.AddFile("", -1, int(pos)-2)
	e, err := parser.ParseExprFrom(fset, "", arg.Arg, 0)
	if err != nil {
		perr := &ParseError{pos, err.Error()}
		if list, ok := err.(scanner.ErrorList); ok && len(list) > 0 {
			perr = &ParseError{pos + token.Pos(list[0].Pos.Offset), list[0].Msg}
		}
		return nil, perr
	}
	return e, nil
}

// ParseArgsExpr parses all the arguments of d, d.Args, as a single Go
// expression, as by [ParseArgExpr].
func ParseArgsExpr(d ast.Directive) (ast.Expr, error) {
	return ParseArgExpr(ast.DirectiveArg{Arg: d.Args, Pos: d.ArgsPos})
}

// A ParseError is an error returned by [ParseArgExpr] or [ParseArgsExpr].
type ParseError struct {
	Pos token.Pos // in the FileSet of the directive
	Msg string
}

func (e *ParseError) Error() string { return e.Msg }

// CheckExpr type-checks expr, an expression in a directive associated with
// node, in the scope that the directive's names refer to. It returns the
// result of [types.CheckExpr], which records type information in info,
// if it is not nil. The positions in expr should be those of the source,
// as with [ParseArgExpr], so that errors refer to the directive.
//
// The scope depends on node:
//
//   - *ast.FuncDecl, *ast.FuncLit: the function body, which sees the type
//     parameters, receiver, parameters and named results. It is an error
//     if the function has no body.
//   - *ast.ForStmt, *ast.RangeStmt, *ast.IfStmt, *ast.SwitchStmt,
//     *ast.TypeSwitchStmt, *ast.SelectStmt: the body, which sees the
//     variables declared in the statement's header.
//   - *ast.BlockStmt: the block.
//   - *ast.GenDecl, *ast.ValueSpec, *ast.DeclStmt, *ast.AssignStmt: the
//     end of the declaration or statement, which sees the names it declares.
//     An ungrouped *ast.GenDecl is treated as its single spec.
//   - *ast.TypeSpec: for a generic type, its type parameters' scope;
//     otherwise, the end of the declaration.
//   - other statements: the beginning of the statement.
//   - *ast.File: the file.
//
// For a struct field, use [CheckFieldExpr]; for an interface method, use
// [CheckMethodExpr].
func CheckExpr(pass *analysis.Pass, node ast.Node, expr ast.Expr, info *types.Info) error {
	pos, err := scopePos(node)
	if err != nil {
		return err
	}
	return types.CheckExpr(pass.Fset, pass.Pkg, pos, expr, info)
}

// scopePos returns the position for CheckExpr to use for node.
func scopePos(node ast.Node) (token.Pos, error) {
	switch n := node.(type) {
	case *ast.FuncDecl:
		if n.Body == nil {
			return token.NoPos, fmt.Errorf("function %s has no body", n.Name.Name)
		}
		return n.Body.Lbrace, nil
	case *ast.FuncLit:
		return n.Body.Lbrace, nil
	case *ast.ForStmt:
		return n.Body.Lbrace, nil
	case *ast.RangeStmt:
		return n.Body.Lbrace, nil
	case *ast.IfStmt:
		return n.Body.Lbrace, nil
	case *ast.SwitchStmt:
		return n.Body.Lbrace, nil
	case *ast.TypeSwitchStmt:
		return n.Body.Lbrace, nil
	case *ast.SelectStmt:
		return n.Body.Lbrace, nil
	case *ast.BlockStmt:
		return n.Lbrace, nil
	case *ast.GenDecl:
		if !n.Lparen.IsValid() && len(n.Specs) == 1 {
			// Ungrouped: the directive applies to the spec.
			return scopePos(n.Specs[0])
		}
		return n.End(), nil
	case *ast.ValueSpec, *ast.DeclStmt, *ast.AssignStmt:
		return n.End(), nil
	case *ast.TypeSpec:
		if n.TypeParams != nil {
			return n.Type.Pos(), nil
		}
		return n.End(), nil
	case ast.Stmt:
		return n.Pos(), nil
	case *ast.File:
		return n.Name.Pos(), nil
	case *ast.Field:
		return token.NoPos, fmt.Errorf("CheckExpr: use CheckFieldExpr for a struct field or CheckMethodExpr for an interface method")
	}
	return token.NoPos, fmt.Errorf("CheckExpr: unsupported node type %T", node)
}

// CheckFieldExpr type-checks expr, an expression in a directive associated
// with a field of the struct type st, and returns the object that expr
// denotes, if any.
//
// If expr is an identifier, or a selector expression x.f1.f2...fn where x
// is an identifier, and x is the name of a field or method of st,
// including promoted ones, then x and each selector are resolved as
// field or method selections, as in a method of st (except that
// unexported names of other packages are not accessible, as in Go).
// The result is the object of the last name.
// The resolved identifiers are recorded in info.Uses, if info is not nil;
// no other type information is recorded.
//
// Otherwise, expr is checked with [types.CheckExpr] in the scope
// enclosing st, recording type information in info, if it is not nil.
// The result is the object denoted by expr, if it is an identifier or a
// selector expression, and nil otherwise.
//
// The positions in expr should be those of the source, as with
// [ParseArgExpr], so that errors refer to the directive.
func CheckFieldExpr(pass *analysis.Pass, st *ast.StructType, expr ast.Expr, info *types.Info) (types.Object, error) {
	styp := pass.TypesInfo.TypeOf(st)
	if styp == nil {
		return nil, fmt.Errorf("CheckFieldExpr: no type for struct")
	}
	// Collect the selector chain x.f1...fn, innermost first.
	var chain []*ast.Ident
	for e := expr; ; {
		if sel, ok := e.(*ast.SelectorExpr); ok {
			chain = append(chain, sel.Sel)
			e = sel.X
			continue
		}
		if id, ok := e.(*ast.Ident); ok {
			chain = append(chain, id)
			slices.Reverse(chain)
		} else {
			chain = nil
		}
		break
	}
	if chain != nil {
		if obj, _, _ := types.LookupFieldOrMethod(styp, true, pass.Pkg, chain[0].Name); obj != nil {
			return selectChain(pass, styp, chain, info)
		}
	}

	// Not a field: check in the scope enclosing st.
	if info == nil {
		info = &types.Info{Uses: make(map[*ast.Ident]types.Object), Selections: make(map[*ast.SelectorExpr]*types.Selection)}
	}
	if err := types.CheckExpr(pass.Fset, pass.Pkg, st.Pos(), expr, info); err != nil {
		return nil, err
	}
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return info.Uses[e], nil
	case *ast.SelectorExpr:
		if sel := info.Selections[e]; sel != nil {
			return sel.Obj(), nil
		}
		return info.Uses[e.Sel], nil // qualified identifier
	}
	return nil, nil
}

// selectChain resolves the names of chain as successive selections,
// starting from a value of type t.
func selectChain(pass *analysis.Pass, t types.Type, chain []*ast.Ident, info *types.Info) (types.Object, error) {
	var obj types.Object
	for _, id := range chain {
		var index []int
		obj, index, _ = types.LookupFieldOrMethod(t, true, pass.Pkg, id.Name)
		if obj == nil {
			msg := fmt.Sprintf("%s undefined (type %s has no field or method %s)", id.Name, t, id.Name)
			if index != nil {
				msg = fmt.Sprintf("ambiguous selector %s", id.Name)
			}
			return nil, types.Error{Fset: pass.Fset, Pos: id.Pos(), Msg: msg}
		}
		if info != nil && info.Uses != nil {
			info.Uses[id] = obj
		}
		t = obj.Type()
	}
	return obj, nil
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

// CheckMethodExpr type-checks expr, an expression in a directive associated
// with method, a method in an interface type. It returns the result of
// [types.CheckExpr], which records type information in info, if it is not
// nil. As with [CheckExpr], the positions in expr should be those of the
// source.
//
// The expression sees the method's parameters and named results, the type
// parameters of the type declaring the interface, if it is generic, and
// everything else in scope where the interface appears: for an interface
// type in a function, the local declarations that precede it, and then the
// file's imports, the package-level declarations and the universe.
//
// If recv is not "", a variable named recv denotes the method's receiver.
// Its type is that of the interface: the named type declaring it,
// instantiated with its own type parameters if it is generic, or the
// interface type itself. A parameter or result named recv hides it.
//
// Go does not let a name in an interface method's signature be referred to
// from any position, so [types.CheckExpr] cannot see the parameters at any
// position in the package. Instead, CheckMethodExpr checks expr in a package
// with the same path as pass.Pkg, whose package scope holds the visible
// objects. (Packages with the same path are the same package to
// go/types, so unexported names are accessible.) As a result, the objects that
// info.Uses records for the receiver and for package names are not those of
// pass.TypesInfo. Every other object is.
func CheckMethodExpr(pass *analysis.Pass, method *ast.Field, recv string, expr ast.Expr, info *types.Info) error {
	ft, ok := method.Type.(*ast.FuncType)
	if !ok || len(method.Names) != 1 {
		return fmt.Errorf("CheckMethodExpr: not an interface method")
	}
	sig := pass.TypesInfo.Scopes[ft]
	fn, _ := pass.TypesInfo.Defs[method.Names[0]].(*types.Func)
	if sig == nil || fn == nil {
		return fmt.Errorf("CheckMethodExpr: no type information for method %s", method.Names[0].Name)
	}
	pkg := types.NewPackage(pass.Pkg.Path(), pass.Pkg.Name())
	scope := pkg.Scope()
	// Insert keeps the first object of each name, so inner scopes, which are
	// visited first, hide outer ones. It does not change the parent of an
	// object that has one, as all these objects do.
	insert := func(s *types.Scope, local bool) {
		for _, name := range s.Names() {
			obj := s.Lookup(name)
			if local && obj.Pos() >= method.Pos() {
				continue // declared after the interface
			}
			if pn, ok := obj.(*types.PkgName); ok {
				// The type checker requires that a package name
				// belong to the package being checked.
				obj = types.NewPkgName(pn.Pos(), pkg, pn.Name(), pn.Imported())
			}
			scope.Insert(obj)
		}
	}
	insert(sig, false)
	if recv != "" {
		scope.Insert(types.NewVar(method.Names[0].Pos(), pkg, recv, recvType(fn)))
	}
	for s := sig.Parent(); s != nil && s != types.Universe; s = s.Parent() {
		// Function-local scopes are below the file scope.
		local := s != pass.Pkg.Scope() && s.Parent() != pass.Pkg.Scope()
		insert(s, local)
	}
	return types.CheckExpr(pass.Fset, pkg, token.NoPos, expr, info)
}

// recvType returns the type of the receiver of fn, an interface method,
// instantiated with its own type parameters if it is generic.
func recvType(fn *types.Func) types.Type {
	t := fn.Signature().Recv().Type()
	if n, ok := t.(*types.Named); ok && n.TypeParams().Len() > 0 && n.TypeArgs().Len() == 0 {
		targs := make([]types.Type, n.TypeParams().Len())
		for i := range targs {
			targs[i] = n.TypeParams().At(i)
		}
		if inst, err := types.Instantiate(nil, n, targs, false); err == nil {
			return inst
		}
	}
	return t
}
