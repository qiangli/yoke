package ask

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/kb"
)

// The one person check, wired to the one place that needs it from outside:
// pkg/kb stamps the origin a page is written with and takes kb confirm only
// under a proven person (story 6cda7aa26efd). kb cannot import ask (the
// TestKBIsALeaf cycle), so the check travels the other way.
func init() {
	kb.PersonCheck = provePerson
}

// PersonProofEnv is for tests only: a `go test` binary or a build with
// -tags bashy_ask_fake takes a caller without agent marks for the person,
// unless this is "real" (the proof below runs) or "none" (it always fails). A
// release build ignores it.
const PersonProofEnv = "BASHY_ASK_PERSON_PROOF"

// DutyTimeout is the pass that denies what nobody answered in time.
const DutyTimeout = "bashy"

// ErrPersonNotProven refuses an answer in the person's name from a command
// that nothing shows the person started. It is always joined to the refusal
// the caller already knows (ErrNotYours, ErrHumanOnly).
var ErrPersonNotProven = errors.New("nothing shows that the person started this command")

// provePerson admits the person at the command line. The variables an agent
// sets are no proof when they are missing, so the processes above the command
// decide: a terminal window or a login, and no agent. There is no fallback;
// where that cannot be read, the page is the way.
func provePerson() error {
	prove := bus.ProveCaller
	if testing.Testing() || fakePerson {
		switch os.Getenv(PersonProofEnv) {
		case "real":
		case "none":
			prove = func() (bus.ProvenCaller, error) { return bus.ProvenCaller{}, errors.New("no terminal in this test") }
		default:
			return nil
		}
	}
	c, err := prove()
	if err == nil && c.Person {
		return nil
	}
	if err == nil {
		err = fmt.Errorf("it runs under %s", c)
	}
	return fmt.Errorf("%w (%w) — the person answers in Needs you on the console page (bashy app), or in a plain terminal window", ErrPersonNotProven, err)
}

// ProvenPreferenceCaller checks whether the caller is the person (from their
// own terminal or a signed-in owner's page via callerHuman), or an agent.
// It uses the same proof checks as approvals (gatewayCommand, callerAgent,
// provePerson, sameHuman).
func ProvenPreferenceCaller(person, callerHuman string) (isPerson bool, agent string, err error) {
	if gatewayCommand() {
		return false, "", fmt.Errorf("%w — only the owner in their own session can set an asked preference", ErrNotYours)
	}
	if strings.TrimSpace(callerHuman) != "" {
		if !sameHuman(callerHuman, person) {
			return false, "", ErrNotYours
		}
		return true, "", nil
	}
	if a := callerAgent(); a != "" {
		return false, a, nil
	}
	if perr := provePerson(); perr != nil {
		if !(testing.Testing() || fakePerson) || os.Getenv(PersonProofEnv) == "real" {
			if c, berr := bus.ProveCaller(); berr == nil {
				if c.Session != "" {
					return false, c.Session, nil
				}
				if c.Tool != "" {
					return false, c.Tool, nil
				}
			}
		}
		return false, "", fmt.Errorf("%w: %w", ErrNotYours, perr)
	}
	return true, "", nil
}
