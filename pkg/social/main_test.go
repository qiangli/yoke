package social

import (
	"os"
	"testing"
)

// Storage checks keep their fetch delays under HOME. The tests must not read or
// hold the developer's own.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "social-test-*")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOME", home)
	os.Setenv("USERPROFILE", home)
	code := m.Run()
	_ = os.RemoveAll(home)
	os.Exit(code)
}
