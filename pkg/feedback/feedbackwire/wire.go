// Package feedbackwire defines the client feedback wire contract.
package feedbackwire

import (
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

const (
	PostPath   = "/api/v1/feedback"
	AdminPath  = "/api/v1/admin/feedback"
	AdminScope = "superadmin"

	MaxRecords = 100
	MaxBody    = 256 * 1024

	MaxVerbWords  = 8
	maxVerbWord   = 32
	MaxFlags      = 32
	maxFlagBytes  = 50
	MaxCauseInput = 8192
	// Redaction can replace each one-byte word with "<redacted>".
	maxCauseOutput = (MaxCauseInput/2)*(len("<redacted>")+1) - 1
)

const Schema = "dhnt-defect-v1"

type Record struct {
	Schema    string    `json:"schema"`
	Signature string    `json:"signature"`
	Verb      string    `json:"verb"`
	Flags     []string  `json:"flags"`
	Code      int       `json:"code"`
	Class     string    `json:"class"`
	Cause     string    `json:"cause"`
	OS        string    `json:"os"`
	Arch      string    `json:"arch"`
	Version   string    `json:"version"`
	Count     int       `json:"count"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
}

type Batch struct {
	Records []Record `json:"records"`
}

type Receipt struct {
	Accepted int `json:"accepted"`
}

// Validate checks the record identity, time range and capture size limits.
func (r Record) Validate() error {
	if r.Schema != Schema {
		return errors.New("unknown feedback schema")
	}
	if !ValidSignature(r.Signature) || r.Count <= 0 || r.FirstSeen.IsZero() || r.LastSeen.IsZero() || r.LastSeen.Before(r.FirstSeen) {
		return errors.New("invalid feedback identity, count or time range")
	}
	words := strings.Fields(r.Verb)
	if len(words) == 0 || len(words) > MaxVerbWords || len(r.Verb) > MaxVerbWords*(maxVerbWord+1)-1 {
		return errors.New("invalid feedback verb length")
	}
	for _, word := range words {
		if len(word) > maxVerbWord {
			return errors.New("invalid feedback verb word length")
		}
	}
	if len(r.Flags) > MaxFlags || len(r.Cause) > maxCauseOutput {
		return errors.New("feedback flags or cause exceed redaction limits")
	}
	for _, flag := range r.Flags {
		if len(flag) > maxFlagBytes {
			return errors.New("feedback flag exceeds redaction limit")
		}
	}
	return nil
}

func ValidSignature(s string) bool {
	_, err := hex.DecodeString(s)
	return len(s) == 16 && err == nil && strings.ToLower(s) == s
}
