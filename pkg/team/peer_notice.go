package team

import (
	"fmt"
	"strings"

	"github.com/qiangli/yoke/pkg/bus"
)

// ReportPeerRequest uses only local assignments. Fall back to the steward
// mailbox if no live supervisor is available.
func ReportPeerRequest(reader, sender string, post func(string) error) error {
	reported := false
	for _, label := range bus.SenderSeats(reader) {
		chain, err := CallerChain(label)
		if err != nil {
			return err
		}
		for _, link := range chain[1:] {
			if link.Liveness.Takeable() || strings.EqualFold(link.Holder, reader) || strings.EqualFold(link.Holder, sender) {
				continue
			}
			if err := post(link.Holder); err != nil {
				return err
			}
			reported = true
			break
		}
	}
	if reported {
		return nil
	}
	// The seat keeps mail even while vacant.
	topic, ok := bus.ResolveRole("steward")
	if !ok {
		return fmt.Errorf("peer-request: missing steward mailbox; check bashy team show and retry bashy inbox")
	}
	return post(topic)
}
