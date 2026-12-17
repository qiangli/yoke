// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
)

const proposalsFile = "proposals.jsonl"

// Proposal records an action the steward would take with automation enabled.
type Proposal struct {
	At      time.Time `json:"at"`
	Action  string    `json:"action"`
	Subject string    `json:"subject"`
	Reason  string    `json:"reason"`
	By      string    `json:"by"`
}

// Propose records a proposed action under the Bashy home.
func Propose(action, subject, reason string) error {
	home, err := Home()
	if err != nil {
		return fmt.Errorf("shape: cannot locate the proposal log: %w; check BASHY_HOME with bashy inspect context", err)
	}
	return ProposeAt(home, action, subject, reason)
}

// ProposeAt records a proposal under an explicitly configured Bashy home.
// The latest reason for the same action and subject is recorded only once.
func ProposeAt(home, action, subject, reason string) (err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("shape: cannot record %s proposal for %s: %w; check the Bashy home with bashy inspect context and fix access to shape/%s", action, subject, err, proposalsFile)
		}
	}()
	p, err := autoPath(home, proposalsFile)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	lock, err := lockfile.AcquireWithin(p+".lock", 5*time.Second,
		lockfile.Holder{Intent: "record steward proposal"})
	if err != nil {
		return err
	}
	defer lock.Release()

	proposals, err := readProposals(p)
	if err != nil {
		return err
	}
	for i := len(proposals) - 1; i >= 0; i-- {
		prev := proposals[i]
		if prev.Action == action && prev.Subject == subject {
			if prev.Reason == reason {
				return nil
			}
			break
		}
	}

	return appendJSONLine(p, Proposal{At: time.Now().UTC().Truncate(time.Second), Action: action, Subject: subject, Reason: reason, By: "steward"})
}

// Proposals reads the Bashy home's proposal log in append order.
func Proposals() ([]Proposal, error) {
	home, err := Home()
	if err == nil {
		var proposals []Proposal
		proposals, err = readProposals(filepath.Join(home, "shape", proposalsFile))
		if err == nil {
			return proposals, nil
		}
	}
	return nil, fmt.Errorf("shape: cannot read the proposal log: %w; check the Bashy home with bashy inspect context and fix access to shape/%s", err, proposalsFile)
}

func readProposals(path string) ([]Proposal, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var proposals []Proposal
	for _, line := range strings.Split(string(data), "\n") {
		var p Proposal
		if strings.TrimSpace(line) != "" && json.Unmarshal([]byte(line), &p) == nil {
			proposals = append(proposals, p)
		}
	}
	return proposals, nil
}
