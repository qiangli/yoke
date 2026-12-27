package git

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const gitBase85 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz!#$%&()*+-;<=>?@^_`{|}~"

func splitApplyBinaryBodies(patch string) []string {
	var bodies []string
	for _, section := range strings.Split(patch, "diff --git ")[1:] {
		if i := strings.Index(section, "GIT binary patch\n"); i >= 0 {
			bodies = append(bodies, section[i+len("GIT binary patch\n"):])
		}
	}
	return bodies
}

func applyBinaryBody(body string, source []byte, reverse bool) ([]byte, error) {
	lines := strings.Split(body, "\n")
	var blocks []struct {
		kind string
		size int
		data []byte
	}
	for i := 0; i < len(lines); {
		line := lines[i]
		if !strings.HasPrefix(line, "literal ") && !strings.HasPrefix(line, "delta ") {
			i++
			continue
		}
		kind, n, _ := strings.Cut(line, " ")
		size, err := strconv.Atoi(n)
		if err != nil || size < 0 {
			return nil, fmt.Errorf("invalid binary patch size")
		}
		i++
		var packed []byte
		for i < len(lines) && lines[i] != "" {
			decoded, err := decodeGit85Line(lines[i])
			if err != nil {
				return nil, err
			}
			packed = append(packed, decoded...)
			i++
		}
		zr, err := zlib.NewReader(bytes.NewReader(packed))
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(zr, int64(size)+1))
		closeErr := zr.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if len(data) != size {
			return nil, fmt.Errorf("binary patch size mismatch")
		}
		blocks = append(blocks, struct {
			kind string
			size int
			data []byte
		}{kind, size, data})
	}
	at := 0
	if reverse {
		at = 1
	}
	if at >= len(blocks) {
		return nil, fmt.Errorf("missing binary patch block")
	}
	b := blocks[at]
	if b.kind == "literal" {
		if len(b.data) != b.size {
			return nil, fmt.Errorf("binary literal size mismatch")
		}
		return b.data, nil
	}
	if len(b.data) != b.size {
		return nil, fmt.Errorf("binary delta size mismatch")
	}
	return applyGitDelta(source, b.data)
}

func decodeGit85Line(line string) ([]byte, error) {
	if line == "" {
		return nil, fmt.Errorf("empty binary line")
	}
	length := 0
	switch c := line[0]; {
	case c >= 'A' && c <= 'Z':
		length = int(c-'A') + 1
	case c >= 'a' && c <= 'z':
		length = int(c-'a') + 27
	default:
		return nil, fmt.Errorf("invalid binary line length")
	}
	encoded := line[1:]
	if len(encoded) != ((length+3)/4)*5 {
		return nil, fmt.Errorf("invalid binary line")
	}
	data := make([]byte, 0, len(encoded)/5*4)
	for i := 0; i < len(encoded); i += 5 {
		var v uint64
		for j := 0; j < 5; j++ {
			d := strings.IndexByte(gitBase85, encoded[i+j])
			if d < 0 {
				return nil, fmt.Errorf("invalid base85 digit")
			}
			v = v*85 + uint64(d)
		}
		if v > 0xffffffff {
			return nil, fmt.Errorf("base85 overflow")
		}
		data = append(data, byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
	}
	return data[:length], nil
}

func applyGitDelta(source, delta []byte) ([]byte, error) {
	pos := 0
	readSize := func() (int, error) {
		n, shift := 0, uint(0)
		for {
			if pos >= len(delta) || shift >= 63 {
				return 0, fmt.Errorf("invalid binary delta")
			}
			b := delta[pos]
			pos++
			n |= int(b&127) << shift
			if b&128 == 0 {
				return n, nil
			}
			shift += 7
		}
	}
	base, err := readSize()
	if err != nil {
		return nil, err
	}
	size, err := readSize()
	if err != nil {
		return nil, err
	}
	if base != len(source) {
		return nil, fmt.Errorf("binary delta base mismatch")
	}
	out := make([]byte, 0, size)
	for pos < len(delta) {
		op := delta[pos]
		pos++
		if op&128 != 0 {
			off, count := 0, 0
			for bit := 0; bit < 4; bit++ {
				if op&(1<<bit) != 0 {
					if pos >= len(delta) {
						return nil, fmt.Errorf("short binary delta")
					}
					off |= int(delta[pos]) << (8 * bit)
					pos++
				}
			}
			for bit := 0; bit < 3; bit++ {
				if op&(1<<(bit+4)) != 0 {
					if pos >= len(delta) {
						return nil, fmt.Errorf("short binary delta")
					}
					count |= int(delta[pos]) << (8 * bit)
					pos++
				}
			}
			if count == 0 {
				count = 65536
			}
			if off < 0 || count > len(source)-off {
				return nil, fmt.Errorf("binary delta copy beyond base")
			}
			out = append(out, source[off:off+count]...)
		} else if op != 0 {
			count := int(op)
			if count > len(delta)-pos {
				return nil, fmt.Errorf("short binary delta")
			}
			out = append(out, delta[pos:pos+count]...)
			pos += count
		} else {
			return nil, fmt.Errorf("invalid binary delta opcode")
		}
		if len(out) > size {
			return nil, fmt.Errorf("binary delta too long")
		}
	}
	if len(out) != size {
		return nil, fmt.Errorf("binary delta size mismatch")
	}
	return out, nil
}
