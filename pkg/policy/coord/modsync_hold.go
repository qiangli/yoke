package coord

import (
	"time"

	"github.com/qiangli/yoke/pkg/gomod"
)

// `bashy mod sync` holds the consumer it is about to change (S936.3), so two
// agents bumping the same consumer's pins are serialized by the claim tool
// instead of a hand-written note. The hold is a named lease keyed on the
// consumer's module path: two clones of the same consumer collide, independent
// consumers do not.
func init() { gomod.SyncHold = holdModSync }

func holdModSync(modulePath, _ string, intent string) (func(), error) {
	dir := DefaultDir()
	name := gomod.SyncHoldName(modulePath)
	self := Self()
	if claims, err := List(dir); err == nil {
		now := time.Now()
		for _, c := range claims {
			if c.Resource == name && c.Holder.Name == self.Name && c.Live(now) {
				return nil, nil // the caller's own hold: keep it after the sync
			}
		}
	}
	if _, err := AcquireResource(dir, name, self, intent, false); err != nil {
		return nil, err
	}
	return func() { _ = ReleaseResource(dir, name, self) }, nil
}
