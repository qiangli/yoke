// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package chat

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Capture follows one launch. Each client owns its offset and polls at its
// own pace. No producer-side queue is needed, even for a stalled viewer.
type Capture struct {
	path              string
	file              *os.File
	offset            int64
	limit             int64
	started           bool
	inPlace           bool
	previous, scratch []byte
}

// A physical terminal answers queries in a replay. Keep its original
// window. Today suppresses terminal answers and can replay more history.
const (
	cliCaptureLimit    = 256 << 10
	ViewerCaptureLimit = 1600 << 10
)

var ErrCaptureChanged = errors.New("capture changed during open")

func OpenCapture(path string, limit int64) (*Capture, error) {
	if limit <= 0 || limit > ViewerCaptureLimit {
		return nil, errors.New("invalid capture limit")
	}
	c := &Capture{path: path, limit: limit, inPlace: runtime.GOOS == "windows" && strings.HasPrefix(filepath.Base(path), "task-live-")}
	_, err := c.refresh()
	if errors.Is(err, ErrCaptureChanged) {
		_, err = c.refresh()
	}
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
		return 0, ErrCaptureChanged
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
	if err != nil || !c.started || st.Size() <= c.offset || st.Size()-c.offset > c.limit {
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
	// A Windows capture can change in place even at the same length.
	// Compare the bounded snapshots, including the bytes before the offset.
	// Reuse both buffers. Do not keep or return a borrowed screen buffer.
	if c.inPlace && end <= ViewerCaptureLimit {
		if cap(c.scratch) < int(end) {
			c.scratch = make([]byte, end, min(ViewerCaptureLimit, end+32768))
		}
		n, e := c.file.ReadAt(c.scratch[:end], 0)
		if e != nil && e != io.EOF {
			return nil, false, false, e
		}
		end = int64(n)
		if !bytes.HasPrefix(c.scratch[:n], c.previous) {
			c.started = false
		}
		c.previous, c.scratch = c.scratch[:n], c.previous
	} else {
		c.previous = nil
	}
	if resized {
		c.started = true
		c.offset = end
		return nil, true, true, nil
	}
	reset = !c.started || end < c.offset || end-c.offset > c.limit
	if reset {
		c.offset = max(int64(0), end-c.limit)
		partial = c.offset > 0
	}
	c.started = true
	if end == c.offset {
		return nil, reset, partial, nil
	}
	data = make([]byte, end-c.offset)
	var n int
	var e error
	if c.inPlace && end <= ViewerCaptureLimit {
		n = copy(data, c.previous[c.offset:])
	} else {
		n, e = c.file.ReadAt(data, c.offset)
	}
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
