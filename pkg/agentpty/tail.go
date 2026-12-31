package agentpty

import (
	"bytes"
	"io"
	"os"
)

// waitTailCap is how much of a capture is read: a screen that changes in
// place keeps characters that were painted long ago.
const waitTailCap = 256 << 10

// ReadWaitTail reads the bottom of one session's capture, cut the way
// the gate classifiers cut it.
func ReadWaitTail(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if st.Size() > waitTailCap {
		if _, err := f.Seek(st.Size()-waitTailCap, io.SeekStart); err != nil {
			return "", err
		}
	}
	b, err := io.ReadAll(io.LimitReader(f, waitTailCap))
	if err != nil {
		return "", err
	}
	if i := bytes.LastIndex(b, []byte("\x1b[2J")); i >= 0 {
		b = b[i+4:]
	}
	return string(b), nil
}
