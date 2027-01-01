package skills

import (
	"runtime"
	"strings"

	"github.com/qiangli/bash/pathconv"
)

// onWindows is a variable so that tests can read arguments as Windows does.
var onWindows = runtime.GOOS == "windows"

// hostPath is a path argument as the host opens it. The shell on Windows
// spells it /c/Users/..., which Go cannot open. A URL or "-" is left alone.
func hostPath(p string) string {
	if !strings.HasPrefix(p, "/") {
		return p
	}
	return pathconv.ToOSMode("", p, onWindows)
}
