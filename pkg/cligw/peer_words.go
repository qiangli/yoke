package cligw

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"
)

// refusePeerWord refuses a word of a peer's tool call that names a file of this
// computer. The form decides, not whether the file exists here: the tool runs
// in another folder and may expand a word by itself. An existing file is only
// one more reason to refuse.
//
// It does not know what a tool does with its input: a tool that reads a list of
// files, or that has settings of its own, is limited only by being offered.
func refusePeerWord(word string) error {
	part := namesHostPath(word, runtime.GOOS == "windows")
	if part == "" {
		value := strings.Trim(word, "\"'(),")
		for _, v := range []string{word, value, value[strings.IndexByte(value, '=')+1:]} {
			if v == "" {
				continue
			}
			if _, err := os.Stat(v); err == nil {
				part = v
				break
			}
		}
	}
	if part == "" {
		return nil
	}
	if len(part) > 80 {
		part = strings.ToValidUTF8(part[:80], "") + "..."
	}
	return fmt.Errorf("host paths are refused for peer tool calls: %q reads as one; pass the file as a bashy://HOST/files-NAME/PATH URI, or write it without the leading / ~ or ..", part)
}

// refusePeerJSON judges every text in a typed call's JSON, decoded, also one
// that a later member of the same name hides.
func refusePeerJSON(raw string) error {
	dec := json.NewDecoder(strings.NewReader(raw))
	for {
		tok, err := dec.Token()
		if err != nil { // the end; the binder has read the same text before
			return nil
		}
		if s, ok := tok.(string); ok {
			if err := refusePeerWord(s); err != nil {
				return err
			}
		}
	}
}

// webSchemes are the addresses a word may hold. Any other scheme with a slash
// after it is read as a path, because //x is a path too.
var webSchemes = []string{"http://", "https://", "ws://", "wss://", "bashy://"}

// namesHostPath returns the part of s that reads as a path outside the tool's
// own folder, or "". It looks at every place where a path can begin: at the
// start, after a separator, and right after a short flag (-f/x). Backslash and
// drive forms count only where the system reads them as paths.
func namesHostPath(s string, windows bool) string {
	sep := func(c byte) bool { return c == '/' || windows && c == '\\' }
	flagEnd := -1 // while i <= flagEnd, i lies in or right after a short flag
	for i := 0; i < len(s); i++ {
		prev, _ := utf8.DecodeLastRuneInString(s[:i])
		first := i == 0 || unicode.IsSpace(prev) || strings.ContainsRune("\"'`", prev)
		if first && (s[i] == '-' || s[i] == '+') {
			flagEnd = i + 1
			for flagEnd < len(s) && isWordByte(s[flagEnd]) {
				flagEnd++
			}
		}
		rest := s[i:]
		inFlag := i > 0 && i <= flagEnd
		begins := first || inFlag || !continuesWord(s, i, prev)
		if begins {
			if n := webAddress(rest); n > 0 {
				i += n - 1
				continue
			}
		}
		if len(rest) >= 6 && strings.EqualFold(rest[:5], "file:") && (rest[5] == '/' || rest[5] == '\\') {
			return rest
		}
		if variablePath(rest, windows) {
			return rest
		}
		if !begins {
			// a/../b and a\..\b leave the folder from the middle of a word.
			if strings.HasPrefix(rest, "..") && sep(s[i-1]) && dotsEnd(rest[2:], sep) {
				return rest
			}
			continue
		}
		switch {
		case s[i] == '/':
			n := len(rest) - len(strings.TrimLeft(rest, "/"))
			alone := n == len(rest) || unicode.IsSpace(rune(rest[n]))
			if alone && i > 0 && unicode.IsSpace(prev) && n < len(rest) {
				continue // "this / that" in a sentence
			}
			return rest
		case strings.HasPrefix(rest, "..") && dotsEnd(rest[2:], sep):
			return rest
		case s[i] == '~' && (len(rest) == 1 || isLetter(rest[1]) || rest[1] == '/' || rest[1] == '\\' || strings.IndexByte(" \t\n\"',:", rest[1]) >= 0):
			return rest
		case windows && s[i] == '\\':
			return rest
		case windows && len(rest) == 2 && isLetter(rest[0]) && rest[1] == ':' && (i == 0 || inFlag || prev == '='):
			return rest
		case windows && len(rest) > 2 && isLetter(rest[0]) && rest[1] == ':' && !unicode.IsSpace(rune(rest[2])):
			return rest // also D:x, a file in the current folder of drive D
		}
	}
	return ""
}

// continuesWord reports whether the character before i belongs to the same
// word, as in and/or, 12/25, C++/Rust, </b> and s/a/b/.
func continuesWord(s string, i int, prev rune) bool {
	if prev == '<' {
		return (i < 2 || s[i-2] != '=') && closingTag(s[i:])
	}
	return unicode.IsLetter(prev) || unicode.IsDigit(prev) || strings.ContainsRune("_.-+*?#%$~)]}/\\", prev)
}

// closingTag recognises /NAME> as in </b>.
func closingTag(s string) bool {
	n := 1
	for n < len(s) && isWordByte(s[n]) {
		n++
	}
	return s[0] == '/' && n > 1 && n < len(s) && s[n] == '>'
}

// webAddress returns the length of the web address s starts with, or 0.
func webAddress(s string) int {
	for _, scheme := range webSchemes {
		if len(s) <= len(scheme) || !strings.EqualFold(s[:len(scheme)], scheme) || s[len(scheme)] == '/' {
			continue
		}
		if n := strings.IndexAny(s, " \t\r\n\"'`,;|\\@"); n >= 0 {
			return n
		}
		return len(s)
	}
	return 0
}

// variablePath recognises $HOME/x, ${HOME}/x and %USERPROFILE%\x.
func variablePath(s string, windows bool) bool {
	end := -1
	switch {
	case strings.HasPrefix(s, "${"):
		end = strings.IndexByte(s, '}')
	case strings.HasPrefix(s, "$"):
		if len(s) > 1 && !isLetter(s[1]) && s[1] != '_' {
			return false
		}
		for end = 0; end+1 < len(s) && isWordByte(s[end+1]); end++ {
		}
	case windows && strings.HasPrefix(s, "%"):
		if n := strings.IndexByte(s[1:], '%'); n > 0 {
			end = n + 1
			for _, c := range []byte(s[1:end]) {
				if !isWordByte(c) {
					return false
				}
			}
		}
	}
	return end > 0 && end+1 < len(s) && (s[end+1] == '/' || s[end+1] == '\\')
}

func dotsEnd(s string, sep func(byte) bool) bool {
	return s == "" || sep(s[0]) || strings.IndexByte(" \t\r\n\"'`,;:)", s[0]) >= 0
}

func isLetter(c byte) bool   { return c|0x20 >= 'a' && c|0x20 <= 'z' }
func isWordByte(c byte) bool { return isLetter(c) || c >= '0' && c <= '9' || c == '_' }
