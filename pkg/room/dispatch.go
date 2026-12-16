package room

// RecordDispatch revises the launcher's live card. Concurrent launches from
// one server have distinct child PIDs even if they share a model.
func (c Card) RecordDispatch(pid int, member string) error {
	if c.ID == "" || member == "" {
		return nil
	}
	c.HarnessPID = pid
	c.HarnessStart, _ = PIDStart(pid)
	c.Member = member
	return Join(c)
}
