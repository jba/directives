//go:directives chk github.com/jba/directives

package a

//chk:hello world
func F() {} // want F:`chk:hello\(world\)`

//other:ignored
func G() {}

type T struct {
	//chk:field
	X int // want X:`chk:field\(\)`
}
