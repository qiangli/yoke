package agentpty

import (
	"bytes"
	"io"
	"os"
)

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
	const tailCap = 32 << 10
	if st.Size() > tailCap {
		if _, err := f.Seek(st.Size()-tailCap, io.SeekStart); err != nil {
			return "", err
		}
	}
	b, err := io.ReadAll(io.LimitReader(f,tailCap))
	if err != nil {
		return "", err
	}
	if i := bytes.LastIndex(b, []byte("\x1b[2J")); i >= 0 {
		b = b[i+4:]
	}
	return string(b), nil
}
