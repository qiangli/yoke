package agentpty

import (
	"encoding/base64"
	"fmt"
	"log/slog"
	"net"
	"strings"
)

// ServeControl answers a control socket for a session that has no terminal (an
// ACP session). Senders use the same frames as for a terminal: a line of prose
// goes to text, exact key bytes go to keys. It returns when ln closes.
func ServeControl(ln net.Listener, text func(string) error, keys func([]byte) error) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go serveControlConn(c, text, keys)
	}
}

func serveControlConn(c net.Conn, text func(string) error, keys func([]byte) error) {
	defer c.Close()
	sc := newPTYControlScanner(c)
	for sc.Scan() {
		line := sc.Text()
		var err error
		switch {
		case isVerifiedEnterFrame(line):
			_, _ = fmt.Fprintf(c, "REFUSED no terminal composer\n")
		case isVerbatimFrame(line):
			var p []byte
			if p, err = base64.StdEncoding.DecodeString(line[2:]); err == nil {
				err = keys(p)
			}
		case isKeyboardFrame(line):
			// No terminal, so there is no keyboard to take.
			_, _ = fmt.Fprintf(c, "REFUSED keyboard held by the ACP session, which has no terminal\n")
		case strings.TrimSpace(line) != "":
			err = text(line)
		}
		if err != nil {
			slog.Warn("agentpty: a control message was not delivered", "err", err)
		}
	}
}
