//go:build !unix

package lockcleanup

func Register(create func() (func(), error)) (func(), error) { return create() }
