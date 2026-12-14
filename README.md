# directives

Package `directives` provides access to the directives (`//tool:name args`
comments, as defined by [`go/ast.ParseDirective`](https://pkg.go.dev/go/ast#ParseDirective))
in Go source files.

```go
in := directives.New(pass.Fset, pass.Files, nil)
for _, d := range in.ForNode(funcDecl) { ... }
```

Directives are associated with AST nodes as comments are by `ast.NewCommentMap`.
The logic is that of the proposed `go/ast.ExtractDirectives`
([jba/go@annotation-support](https://github.com/jba/go/tree/annotation-support)).
