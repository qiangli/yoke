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

type applyBinaryBlock struct {
	kind string
	data []byte
}

// Binary blocks end with a blank line, including the last block in a patch.
func readApplyBinary(lines []string, header int) ([]applyBinaryBlock, int, error) {
	var blocks []applyBinaryBlock
	i := header + 1
	for i < len(lines) {
		kind, n, ok := strings.Cut(lines[i], " ")
		if !ok || (kind != "literal" && kind != "delta") {
			break
		}
		size, e := strconv.Atoi(n)
		if e != nil || size < 0 {
			return nil, i, corruptPatch(i + 1)
		}
		i++
		var packed []byte
		for i < len(lines)-1 && lines[i] != "" {
			data, e := decodeGit85Line(lines[i])
			if e != nil {
				return nil, i, corruptPatch(i + 1)
			}
			packed = append(packed, data...)
			i++
		}
		if i >= len(lines)-1 || lines[i] != "" {
			return nil, i, corruptPatch(i + 1)
		}
		zr, e := zlib.NewReader(bytes.NewReader(packed))
		if e != nil {
			return nil, i, corruptPatch(i + 1)
		}
		data, e := io.ReadAll(io.LimitReader(zr, int64(size)+1))
		closeErr := zr.Close()
		if e != nil || closeErr != nil || len(data) != size {
			return nil, i, corruptPatch(i + 1)
		}
		blocks = append(blocks, applyBinaryBlock{kind, data})
		i++
		if len(blocks) > 2 {
			return nil, i, corruptPatch(i)
		}
	}
	if len(blocks) == 0 {
		return nil, header, corruptPatch(header + 1)
	}
	return blocks, i - 1, nil
}

func (f applyFile) binaryResult(source []byte, reverse bool) ([]byte, error) {
	at := 0
	if reverse {
		at = 1
	}
	if at >= len(f.blocks) {
		return nil, fmt.Errorf("missing binary patch block")
	}
	block := f.blocks[at]
	if block.kind == "literal" {
		return block.data, nil
	}
	return applyGitDelta(source, block.data)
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
