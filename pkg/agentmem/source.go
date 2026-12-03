// Copyright (c) 2026 qiangli
// See LICENSE for licensing information.

package agentmem

import (
	"fmt"
	"path/filepath"

	"github.com/qiangli/yoke/pkg/handoff"
)

// Sources resolves pointers in an index. Missing records may return empty
// strings or an error matching fs.ErrNotExist.
type Sources interface {
	HandoffBrief(id string) (continuity, next string, err error)
	SprintContinuity(uuid string) (string, error)
	RoomTail(roomID string, turns, maxBytes int) (string, error)
}

// HandoffSource reads the local handoff store. Embed it in a Sources
// implementation to add sprint and room lookups.
type HandoffSource struct{}

// HandoffBrief loads the continuity and next action for a handoff ID.
func (HandoffSource) HandoffBrief(id string) (continuity, next string, err error) {
	if !validComponent(id) {
		return "", "", fmt.Errorf("agentmem: invalid handoff ID %q", id)
	}
	record, err := handoff.Load(filepath.Join(handoff.DefaultDir(), id+".json"))
	if err != nil {
		return "", "", err
	}
	return record.Continuity, record.NextAction, nil
}

// SprintContinuity returns no data when only a handoff source is configured.
func (HandoffSource) SprintContinuity(string) (string, error) { return "", nil }

// RoomTail returns no data when only a handoff source is configured.
func (HandoffSource) RoomTail(string, int, int) (string, error) { return "", nil }
