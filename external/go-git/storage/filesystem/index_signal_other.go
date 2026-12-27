//go:build !unix

package filesystem

func registerIndexLock(create func() (func(), error)) (func(), error) { return create() }
