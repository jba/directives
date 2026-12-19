package directives

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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

// VetFile is the name of the files read by [ParseVets].
const VetFile = "go.vet"

// ParseVets reads the go.vet files in dir and its ancestors, up to and
// including the nearest one containing a go.mod file (or, if there is none,
// the root), with [ParseFile], and returns the declarations of their
// directives lines. A declaration in a lower directory replaces those for
// the same path in higher ones. The result holds the declarations of dir's
// go.vet file first, in order, then those of its parent that are not
// replaced, and so on.
//
// A missing go.vet file is not an error. If any file cannot be read or
// parsed, ParseVets returns the errors of all of them.
func ParseVets(dir string) ([]Decl, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	var (
		decls []Decl
		seen  = make(map[string]bool) // paths declared in lower directories
		errs  []error
	)
	for {
		fds, err := ParseFile(filepath.Join(dir, VetFile))
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			errs = append(errs, err)
		default:
			var here []string
			for _, d := range fds {
				if !seen[d.Path] {
					decls = append(decls, d)
					here = append(here, d.Path)
				}
			}
			for _, p := range here {
				seen[p] = true
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return decls, nil
}
