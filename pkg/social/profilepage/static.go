// Package profilepage contains the static document checks shared by the
// owner verifier and the profile serving seam.
package profilepage

import (
	"bytes"
	"errors"
	"io"
	"net/url"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// MaxMarkup is the cap on document bytes other than the selected card values.
const MaxMarkup = 64 << 10

// CheckStatic checks the portable subset used by profile documents. The
// owner verifier also compares the chrome and card with their frozen inputs.
func CheckStatic(document []byte) error {
	if !utf8.Valid(document) || bytes.ContainsRune(document, 0) {
		return errors.New("profile page: document must be valid UTF-8")
	}
	reader := html.NewTokenizer(bytes.NewReader(document))
	var doctype, roots, heads, bodies, styles int
	inStyle := false
	for {
		token := reader.Next()
		switch token {
		case html.ErrorToken:
			if reader.Err() != io.EOF {
				return errors.New("profile page: invalid HTML")
			}
			if doctype != 1 || roots != 1 || heads != 1 || bodies != 1 || styles != 1 || inStyle {
				return errors.New("profile page: expected one complete HTML document with inline CSS")
			}
			return nil
		case html.DoctypeToken:
			if !strings.EqualFold(reader.Token().Data, "html") {
				return errors.New("profile page: expected HTML5 doctype")
			}
			doctype++
		case html.StartTagToken, html.SelfClosingTagToken:
			tag := reader.Token()
			switch tag.Data {
			case "html":
				roots++
			case "head":
				heads++
			case "body":
				bodies++
			case "style":
				styles++
				inStyle = true
			case "title", "meta", "link", "img", "header", "main", "footer", "section", "article", "div",
				"span", "p", "strong", "em", "small", "h1", "h2", "h3", "ul", "ol", "li",
				"dl", "dt", "dd", "nav", "a", "svg", "g", "path", "rect", "circle":
			default:
				return errors.New("profile page: element outside the static document contract")
			}
			if err := checkAttributes(tag); err != nil {
				return err
			}
		case html.EndTagToken:
			if reader.Token().Data == "style" {
				inStyle = false
			}
		case html.TextToken:
			if inStyle && !staticCSS(string(reader.Text())) {
				return errors.New("profile page: CSS may only use local styles")
			}
		}
	}
}

func staticCSS(css string) bool {
	css = strings.ToLower(css)
	// Exclude CSS constructs that can hide external loads behind escaped
	// identifiers, comments, at-rules or resource-valued functions.
	css = strings.ReplaceAll(css, "@media", "")
	if strings.ContainsAny(css, "\\@") || strings.Contains(css, "/*") {
		return false
	}
	for i, ch := range css {
		if ch != '(' {
			continue
		}
		start := i
		for start > 0 && (css[start-1] >= 'a' && css[start-1] <= 'z' || css[start-1] == '-') {
			start--
		}
		switch css[start:i] {
		case "", "var", "min", "max", "clamp", "calc", "rgb", "rgba", "repeat", "minmax", "inset":
		default:
			return false
		}
	}
	return true
}

func checkAttributes(tag html.Token) error {
	attrs := make(map[string]string, len(tag.Attr))
	for _, attr := range tag.Attr {
		if _, duplicate := attrs[attr.Key]; duplicate || attr.Namespace != "" {
			return errors.New("profile page: duplicate or namespaced attribute")
		}
		attrs[attr.Key] = attr.Val
		switch attr.Key {
		case "id", "class", "lang", "role", "aria-hidden", "aria-label", "type", "rel", "sizes",
			"media", "charset", "name", "content", "href", "viewbox", "width", "height", "src", "alt",
			"d", "x", "y", "rx", "cx", "cy", "r", "fill", "stroke", "stroke-width":
		default:
			return errors.New("profile page: forbidden attribute")
		}
		if strings.Contains(strings.ToLower(attr.Val), "url(") {
			return errors.New("profile page: resource-valued attribute")
		}
	}
	if _, ok := attrs["src"]; ok && tag.Data != "img" {
		return errors.New("profile page: unexpected resource attribute")
	}
	switch tag.Data {
	case "meta":
		if attrs["charset"] != "utf-8" && attrs["name"] != "viewport" {
			return errors.New("profile page: forbidden metadata")
		}
	case "link":
		if (attrs["rel"] != "icon" && attrs["rel"] != "apple-touch-icon") ||
			!sharedIcon(attrs["href"]) {
			return errors.New("profile page: only same-origin icons may load")
		}
	case "img":
		if attrs["src"] != "/brand/dhnt-mark.svg" || attrs["alt"] != "" {
			return errors.New("profile page: only the shared decorative mark may load")
		}
	case "a":
		if !safeNavigation(attrs["href"]) {
			return errors.New("profile page: invalid navigation target")
		}
	default:
		if _, ok := attrs["href"]; ok {
			return errors.New("profile page: unexpected URL attribute")
		}
	}
	return nil
}

func safeNavigation(raw string) bool {
	if raw == "/" || raw == "#agents" {
		return true
	}
	if strings.ContainsAny(raw, "\\\r\n\t") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return false
	}
	switch u.Scheme {
	case "http", "https":
		return u.Hostname() != ""
	case "mailto", "tel":
		return u.Opaque != ""
	default:
		return false
	}
}

// SafeWebURL is the navigation policy for the card's links and agent routes.
func SafeWebURL(raw string) bool {
	return (strings.HasPrefix(raw, "https://") || strings.HasPrefix(raw, "http://")) && safeNavigation(raw)
}

func sharedIcon(path string) bool {
	switch path {
	case "/brand/dhnt-mark.svg", "/brand/dhnt-mark-dark.svg", "/brand/dhnt-mark-32.png", "/brand/dhnt-mark-180.png":
		return true
	default:
		return false
	}
}
