// Package directives provides access to the directives in Go source files.
//
// Directives are line comments of the form "//tool:name args", as defined by
// [ast.ParseDirective].
package directives

import (
	"go/ast"
	"go/token"
	"strings"
	"unicode"
)

// An Inspector holds the directives of a set of files, grouped by the node
// they apply to.
type Inspector struct {
	directives map[ast.Node][]ast.Directive
}

// New returns an Inspector for the directives of all tools in files,
// which must have been parsed with [parser.ParseComments] using fset.
//
// Directives are associated with nodes as comments are by [ast.NewCommentMap].
// Within each node's list, directives are in source order.
//
// A line comment that begins with "//tool:", where tool is a valid tool name,
// but that is not a valid directive, is malformed. For example, "//tool:"
// alone, "//tool: name" and "//tool:Name" are malformed. A malformed
// directive is included as a Directive with an empty Name, whose Args holds
// the text following the colon, without leading or trailing space.
func New(fset *token.FileSet, files []*ast.File) *Inspector {
	m := make(map[ast.Node][]ast.Directive)
	for _, f := range files {
		for node, groups := range ast.NewCommentMap(fset, f, f.Comments) {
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
	return &Inspector{directives: m}
}

// Directives returns the directives associated with n, in source order.
// The caller must not modify the result.
func (in *Inspector) Directives(n ast.Node) []ast.Directive {
	return in.directives[n]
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
	for i := range len(tool) {
		if b := tool[i]; !('a' <= b && b <= 'z' || '0' <= b && b <= '9') {
			return false
		}
	}
	return true
}
