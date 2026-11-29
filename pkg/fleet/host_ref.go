package fleet

import (
	"fmt"

	"github.com/qiangli/yoke/pkg/ref"
)

func (c *Catalog) refHost(id string) (ref.Node, error) {
	h, ok := c.Host(id)
	if !ok {
		_, errs := c.Hosts()
		if err := storeErr(errs); err != nil {
			return ref.Node{}, err
		}
		return ref.Node{}, fmt.Errorf("fleet: host %q: %w", id, ref.ErrNotFound)
	}
	n := ref.NewNode(ref.Host, h.Name)
	n.Title = firstNonEmpty(h.Display, h.Target())
	n.Status = h.Ring.String()
	n.Where = h.Ring.String()
	n.Open = "bashy whois " + h.Name
	return n, nil
}
