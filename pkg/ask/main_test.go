package ask

import (
	"os"
	"testing"

	"github.com/qiangli/yoke/pkg/testenv"
)

func TestMain(m *testing.M) {
	os.Exit(runIsolatedTests(m))
}

func runIsolatedTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "ask-tests-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	if err := testenv.IsolateHome(dir); err != nil {
		panic(err)
	}
	return m.Run()
}
