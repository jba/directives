package directives

import (
	"go/ast"
	"log"
	"reflect"
	"runtime"
	"strings"

	"golang.org/x/tools/go/analysis"
)

// Filter returns an Inspector holding the subset of in's directives that are
// meant for analyzer a.
//
// A file declares the directive prefixes (tools) of an analyzer with
// file-level directives of the form
//
//	//go:directive PREFIX PATH
//
// where PATH is the import path of the package declaring the analyzer
// (see below). For each file, Filter keeps the directives whose Tool is the
// PREFIX of a //go:directive in that file whose PATH matches a. If the file
// has no //go:directive whose PATH matches a, Filter keeps the directives
// whose Tool is defaultPrefix.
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
	path := analyzerPkgPath(a)
	out := &Inspector{
		fset:             in.fset,
		files:            in.files,
		directives:       make(map[ast.Node][]ast.Directive),
		goDirectiveDecls: in.goDirectiveDecls,
	}
	// The prefixes selected for each file.
	prefixes := make(map[*ast.File]map[string]bool)
	for _, f := range in.files {
		ps := make(map[string]bool)
		for _, d := range in.directives[f] {
			if d.Tool != "go" || d.Name != "directive" {
				continue
			}
			args := strings.Fields(d.Args)
			if len(args) != 2 || !validTool(args[0]) {
				log.Printf("%s: invalid //go:directive: want //go:directive PREFIX PATH", in.fset.Position(d.Slash))
				continue
			}
			if path != "" && args[1] == path {
				ps[args[0]] = true
			}
		}
		if len(ps) == 0 {
			ps[defaultPrefix] = true
		}
		prefixes[f] = ps
	}
	for node, ds := range in.directives {
		ps := prefixes[in.fileOf(node)]
		var kept []ast.Directive
		for _, d := range ds {
			if ps[d.Tool] {
				kept = append(kept, d)
			}
		}
		if kept != nil {
			out.directives[node] = kept
		}
	}
	return out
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
