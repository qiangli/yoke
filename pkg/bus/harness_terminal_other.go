//go:build !linux && !darwin

package bus

import "github.com/qiangli/yoke/pkg/ctty"

func harnessAttended(pid int) bool {
	t, err := ctty.Open()
	if err != nil {
		return false
	}
	t.Close()
	return true
}
