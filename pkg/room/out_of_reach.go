package room

// A process inside an agent's sandbox may not signal one outside it, so the
// card of its own launcher reads as dead there. These functions answer for
// such cards alone. They are kept apart from cardAlive on purpose: the same
// refusal comes from a stranger's process that took over a dead holder's pid,
// and a card seen by everyone would let any process below the launcher pass
// for the session.

// heldOutOfReach reports that the holder's pid runs, that this process may not
// signal it, and that its account or its birth time says it is the one recorded
// and neither says otherwise. Such a card is not removed from here; a reader
// outside the sandbox will judge it.
func heldOutOfReach(c Card) bool {
	held, _ := acrossSandbox(c)
	return held
}

// acrossSandbox says whether c is held out of reach, and whether account and
// birth time prove the holder.
func acrossSandbox(c Card) (held, proven bool) {
	pid := holderPID(c)
	if pid <= 0 || !pidNotPermitted(pid) {
		return false, false
	}
	var is holderFacts
	is.mine, is.ownerKnown = processOwner(pid)
	is.start, is.startKnown = pidStart(pid)
	return is.judge(c.HolderStart)
}

// holderFacts is what this process can read about the holder's pid now.
type holderFacts struct {
	mine, ownerKnown bool
	start            string
	startKnown       bool
}

// judge compares the facts with the recorded birth time. A known difference
// says that the holder is gone. One known agreement holds the card, both prove
// it. Where neither can be read, as with a restricted /proc, the card is
// treated as any other whose holder does not answer.
func (is holderFacts) judge(recorded string) (held, proven bool) {
	startKnown := is.startKnown && is.start != "" && recorded != ""
	if is.ownerKnown && !is.mine || startKnown && is.start != recorded {
		return false, false
	}
	return is.ownerKnown || startKnown, is.ownerKnown && startKnown
}

// LaunchesOutOfReach returns the launch records PeekMembers hides because
// their launcher is out of reach. A caller must match HarnessPID and
// HarnessStart with an ancestor of its own before it believes the name. A
// record whose launcher cannot be checked comes without HarnessStart, so that
// it proves nobody but is not overlooked either; a record whose agent has
// ended is left out.
func LaunchesOutOfReach() ([]Card, error) {
	cards, err := allCards()
	if err != nil {
		return nil, err
	}
	var out []Card
	for _, c := range cards {
		held, proven := acrossSandbox(c)
		if c.HarnessPID <= 0 || !held {
			continue
		}
		if start, ok := pidStart(c.HarnessPID); ok && c.HarnessStart != "" && start != c.HarnessStart {
			continue // its agent has ended, whoever launched it
		}
		// The holder of a session claim is another process than the launcher.
		if !proven || holderPID(c) != c.PID {
			c.HarnessStart = ""
		}
		out = append(out, c)
	}
	// Two names for one agent prove neither.
	for i := range out {
		for j := range i {
			if out[i].HarnessPID == out[j].HarnessPID && out[i].Member != out[j].Member {
				out[i].HarnessStart, out[j].HarnessStart = "", ""
			}
		}
	}
	return out, nil
}
