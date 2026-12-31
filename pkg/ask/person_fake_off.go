//go:build !bashy_ask_fake

package ask

// fakePerson is false in every normal build: the stand-in for a person is
// honoured only inside a `go test` binary.
const fakePerson = false
