package teamctl

import (
	"os"
	"time"

	"github.com/qiangli/yoke/pkg/teamrun"
)

func killProcess(a teamrun.Agent, _ time.Duration) error {
	p, err := os.FindProcess(a.PID)
	if err != nil {
		return err
	}
	return p.Kill()
}
