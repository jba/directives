package directives

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
)

// ParseFile reads the named file, which has the syntax of a go.mod file,
// and returns the declarations of its directive lines, in order:
//
//	directive PREFIX PATH
//
// or, as in go.mod, a block:
//
//	directive (
//		PREFIX PATH
//		PREFIX PATH
//	)
//
// Each declares that PREFIX is a directive prefix of the tool identified by
// PATH, like a //go:directive line in a Go file (see [Inspector.FilterPath]).
// The result can be passed to [New]. PREFIX and PATH may be quoted.
//
// Other lines are ignored, as are the go.mod statements they form, unless
// they are syntactically invalid. It is an error if PREFIX is not a valid
// tool name or PATH is empty.
func ParseFile(filename string) ([]Decl, error) {
	data, err := os.ReadFile(filename)
	if err != nil {
		return nil, err
	}
	f, err := modfile.ParseLax(filename, data, nil)
	if err != nil {
		return nil, err
	}
	var decls []Decl
	var errs []string
	add := func(line *modfile.Line, args []string) {
		d, err := parseDecl(args)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s:%d: %v", filename, line.Start.Line, err))
			return
		}
		decls = append(decls, d)
	}
	for _, stmt := range f.Syntax.Stmt {
		switch x := stmt.(type) {
		case *modfile.Line:
			if len(x.Token) > 0 && x.Token[0] == "directive" {
				add(x, x.Token[1:])
			}
		case *modfile.LineBlock:
			if len(x.Token) == 1 && x.Token[0] == "directive" {
				for _, l := range x.Line {
					add(l, l.Token)
				}
			}
		}
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	return decls, nil
}

// parseDecl parses the arguments of a directive line.
func parseDecl(args []string) (Decl, error) {
	if len(args) != 2 {
		return Decl{}, fmt.Errorf("invalid directive line: want directive PREFIX PATH")
	}
	var unq [2]string
	for i, a := range args {
		if strings.HasPrefix(a, `"`) || strings.HasPrefix(a, "`") {
			u, err := strconv.Unquote(a)
			if err != nil {
				return Decl{}, fmt.Errorf("invalid quoted string %s", a)
			}
			a = u
		}
		unq[i] = a
	}
	if !validTool(unq[0]) {
		return Decl{}, fmt.Errorf("invalid directive prefix %q", unq[0])
	}
	if unq[1] == "" {
		return Decl{}, fmt.Errorf("empty directive path")
	}
	return Decl{Prefix: unq[0], Path: unq[1]}, nil
}
