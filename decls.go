package directives

import (
	"errors"
	"fmt"

	"golang.org/x/mod/modfile"
)

// DirectivesFile is the name of the file declaring a package's directive
// prefixes.
const DirectivesFile = "go.directives"

// A Decl is a declaration in a go.directives file:
//
//	directive PREFIX PATH
//
// The file uses the syntax of go.mod files. "directive" is the only verb,
// and it may be used in a block:
//
//	directive (
//		chk example.com/chk
//		dbc github.com/jba/dbc
//	)
//
// PREFIX and PATH are unquoted. PREFIX must be a valid directive tool name
// (see [ast.Directive]): one or more lower-case ASCII letters and digits.
type Decl struct {
	Prefix string
	Path   string
}

// parseDirectiveDecls parses the contents of a go.directives file.
// filename is used only in error messages.
// It returns the valid declarations, in order, and an error listing
// every problem found.
func parseDirectiveDecls(filename string, data []byte) ([]Decl, error) {
	// modfile has no exported syntax-only parser. ParseLax parses the
	// syntax and interprets only a few go.mod verbs (such as go and
	// module), ignoring others; we interpret the syntax tree ourselves.
	f, err := modfile.ParseLax(filename, data, nil)
	if err != nil {
		return nil, err
	}
	var (
		decls []Decl
		errs  []error
	)
	errorf := func(line *modfile.Line, format string, args ...any) {
		errs = append(errs, fmt.Errorf("%s:%d: %s", filename, line.Start.Line, fmt.Sprintf(format, args...)))
	}
	parseLine := func(line *modfile.Line, verb string, args []string) {
		if verb != "directive" {
			errorf(line, "unknown verb %q (want %q)", verb, "directive")
			return
		}
		if len(args) != 2 {
			errorf(line, "usage: directive PREFIX PATH")
			return
		}
		for _, a := range args {
			if a[0] == '"' || a[0] == '`' {
				errorf(line, "%s: arguments must not be quoted", a)
				return
			}
		}
		prefix, path := args[0], args[1]
		if !validTool(prefix) {
			errorf(line, "invalid prefix %q: must be lower-case ASCII letters and digits", prefix)
			return
		}
		decls = append(decls, Decl{Prefix: prefix, Path: path})
	}
	for _, stmt := range f.Syntax.Stmt {
		switch stmt := stmt.(type) {
		case *modfile.Line:
			if len(stmt.Token) > 0 {
				parseLine(stmt, stmt.Token[0], stmt.Token[1:])
			}
		case *modfile.LineBlock:
			for _, line := range stmt.Line {
				parseLine(line, stmt.Token[0], line.Token)
			}
		}
	}
	return decls, errors.Join(errs...)
}
