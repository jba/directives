package directives

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
)

// ParseFile reads the named file, which has the syntax of a go.mod file,
// and returns the declarations of its directives lines, in order:
//
//	directives PREFIX... PATH
//
// or, as in go.mod, a block:
//
//	directives (
//		PREFIX... PATH
//		PREFIX... PATH
//	)
//
// Each establishes the prefixes of the tool identified by PATH, like a
// //go:directives line in a Go file (see [Inspector.FilterPath]). The
// result can be passed to [New]. PREFIXes and PATH may be quoted.
//
// Other lines are ignored, as are the go.mod statements they form, unless
// they are syntactically invalid. It is an error if a PREFIX is not a valid
// tool name, if there is no PREFIX, if PATH is empty, or if two lines have the same
// PATH.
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
	seen := make(map[string]int) // line of each path
	add := func(line *modfile.Line, args []string) {
		errorf := func(format string, args ...any) {
			errs = append(errs, fmt.Sprintf("%s:%d: ", filename, line.Start.Line)+fmt.Sprintf(format, args...))
		}
		for i, a := range args {
			if strings.HasPrefix(a, `"`) || strings.HasPrefix(a, "`") {
				u, err := strconv.Unquote(a)
				if err != nil {
					errorf("invalid quoted string %s", a)
					return
				}
				args[i] = u
			}
		}
		prefixes, path, ok := declArgs(args)
		if !ok {
			errorf("invalid directives line: want directives PREFIX... PATH")
			return
		}
		if l, ok := seen[path]; ok {
			errorf("directives for %s repeats line %d", path, l)
			return
		}
		seen[path] = line.Start.Line
		decls = append(decls, Decl{Prefixes: prefixes, Path: path})
	}
	for _, stmt := range f.Syntax.Stmt {
		switch x := stmt.(type) {
		case *modfile.Line:
			if len(x.Token) > 0 && x.Token[0] == "directives" {
				add(x, slices.Clone(x.Token[1:]))
			}
		case *modfile.LineBlock:
			if len(x.Token) == 1 && x.Token[0] == "directives" {
				for _, l := range x.Line {
					add(l, slices.Clone(l.Token))
				}
			}
		}
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	return decls, nil
}
