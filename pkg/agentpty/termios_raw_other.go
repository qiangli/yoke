//go:build !unix

package agentpty

import "os"

// Keep the existing redraw behavior on non-Unix platforms (including Windows),
// where Unix termios ICANON is unavailable.
func ptyInRawMode(*os.File) bool { return true }
