package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// GatewayRecordFDEnv marks descriptor 3 of a gateway child as its record.
const GatewayRecordFDEnv = "BASHY_GATEWAY_RECORD_FD"

// GatewayRecordOffer is the parent's half of one launch: a socket pair the
// parent makes itself, whose child end becomes descriptor 3. The parent
// answers only the process it started.
//
// What this proves, and no more: the record came from the parent process
// itself (the kernel names the socket's maker), that parent runs this
// executable under a name that is not a shell, with the server's entry
// point, and it answered for this child's process id. A program of the same
// user with full freedom (a debugger, code injected into the server, its own
// build of a server) can still deceive; this check does not claim otherwise.
type GatewayRecordOffer struct {
	child, parent *os.File
	record        GatewayRecord
}

// OfferGatewayRecord attaches the child end to cmd. Where the host has no
// socket peer check (Windows), it returns an error and the caller sends no
// record: the child then records "assistant via gateway".
func OfferGatewayRecord(cmd *exec.Cmd, record GatewayRecord) (*GatewayRecordOffer, error) {
	parent, child, err := newRecordSocketPair()
	if err != nil {
		return nil, err
	}
	cmd.ExtraFiles = []*os.File{child}
	cmd.Env = append(cmd.Env, GatewayRecordFDEnv+"=3")
	return &GatewayRecordOffer{child: child, parent: parent, record: record}, nil
}

// Run starts cmd, answers the one child it started, and waits. A nil offer
// runs cmd plainly.
func (o *GatewayRecordOffer) Run(cmd *exec.Cmd) error {
	if o == nil {
		return cmd.Run()
	}
	defer o.parent.Close()
	err := cmd.Start()
	o.child.Close()
	if err != nil {
		return err
	}
	if conn, err := net.FileConn(o.parent); err == nil {
		go func() {
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
			var asked int
			if _, err := fmt.Fscanln(conn, &asked); err == nil && asked == cmd.Process.Pid {
				_ = json.NewEncoder(conn).Encode(o.record)
			}
		}()
	}
	return cmd.Wait()
}

// ProveGatewayParent reads the record on f (closing it) only when parentOK
// (the caller's check of the parent's executable and entry point) holds and
// f is a socket the parent process itself made, which answers for this
// process id. Anything else yields no record and no error.
func ProveGatewayParent(f *os.File, parentOK bool) (GatewayRecord, bool) {
	defer f.Close()
	if !parentOK || !parentMadeSocket(f) {
		return GatewayRecord{}, false
	}
	conn, err := net.FileConn(f)
	if err != nil {
		return GatewayRecord{}, false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := fmt.Fprintf(conn, "%d\n", os.Getpid()); err != nil {
		return GatewayRecord{}, false
	}
	var r GatewayRecord
	if err := json.NewDecoder(io.LimitReader(conn, 4096)).Decode(&r); err != nil || r.Owner == "" {
		return GatewayRecord{}, false
	}
	return r, true
}

var errNoRecordSocket = errors.New("gateway record: no socket peer check on this host")

// shellInvoked reports a process started under a shell's name: bashy run as
// sh or bash executes its first argument as a script, so its arguments say
// nothing about what it runs.
func shellInvoked(args []string) bool {
	if len(args) == 0 {
		return true
	}
	name := strings.ToLower(strings.TrimPrefix(filepath.Base(args[0]), "-"))
	switch strings.TrimSuffix(name, ".exe") {
	case "sh", "bash", "rbash", "dash", "ash", "ksh", "mksh", "zsh", "fish", "csh", "tcsh":
		return true
	}
	return false
}
