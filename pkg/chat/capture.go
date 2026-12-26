// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package chat

import (
	"bytes"
	"errors"
	"io"
	"os"
)

// Capture follows one launch. Each client owns its offset and polls at its
// own pace. No producer-side queue is needed, even for a stalled viewer.
type Capture struct {
	path    string
	file    *os.File
	offset  int64
	started bool
}

const captureLimit = 1600 << 10

func OpenCapture(path string) (*Capture, error) {
	c := &Capture{path: path}
	_, err := c.refresh()
	if err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Capture) Close() error { return c.file.Close() }

func (c *Capture) refresh() (int64, error) {
	st, err := os.Lstat(c.path)
	if err != nil {
		return 0, err
	}
	if !st.Mode().IsRegular() {
		return 0, errors.New("not a regular capture")
	}
	if c.file != nil {
		old, e := c.file.Stat()
		if e != nil {
			return 0, e
		}
		if os.SameFile(st, old) {
			return old.Size(), nil
		}
	}
	f, e := os.Open(c.path)
	if e != nil {
		return 0, e
	}
	actual, e := f.Stat()
	if e != nil || !os.SameFile(actual, st) {
		f.Close()
		return 0, errors.New("capture changed during open")
	}
	if c.file != nil {
		c.file.Close()
	}
	c.file = f
	c.started = false
	return actual.Size(), nil
}

// Drain reads only the original open file after a process exits. Never
// reopen a reused name, rewind a truncated file or replay a new launch.
func (c *Capture) Drain() []byte {
	st, err := c.file.Stat()
	if err != nil || !c.started || st.Size() <= c.offset || st.Size()-c.offset > captureLimit {
		return nil
	}
	b := make([]byte, st.Size()-c.offset)
	n, _ := c.file.ReadAt(b, c.offset)
	c.offset += int64(n)
	return b[:n]
}

// ReadUpdate returns a fresh screen on first use, rotation, truncation or
// overrun. A resize discards the old width and awaits the program's redraw.
func (c *Capture) ReadUpdate(resized bool) (data []byte, reset, partial bool, err error) {
	end, err := c.refresh()
	if err != nil {
		return nil, false, false, err
	}
	if resized {
		c.started = true
		c.offset = end
		return nil, true, true, nil
	}
	reset = !c.started || end < c.offset || end-c.offset > captureLimit
	if reset {
		c.offset = max(int64(0), end-captureLimit)
		partial = c.offset > 0
	}
	c.started = true
	if end == c.offset {
		return nil, reset, partial, nil
	}
	data = make([]byte, end-c.offset)
	n, e := c.file.ReadAt(data, c.offset)
	if e != nil && e != io.EOF {
		return nil, false, false, e
	}
	c.offset += int64(n)
	data = data[:n]
	if partial {
		// Skip the cut character or control string. Restart at a new
		// escape or line, never inside a parameter or UTF-8 sequence.
		if i := bytes.IndexAny(data, "\x1b\n"); i >= 0 {
			data = data[i:]
		} else {
			data = nil
		}
	}
	return data, reset, partial, nil
}
