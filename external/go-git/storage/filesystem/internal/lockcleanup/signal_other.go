// Modified for yoke; the changes are described in README.yoke.md.

//go:build !unix

package lockcleanup

func Register(create func() (func(), error)) (func(), error) { return create() }
