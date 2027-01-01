package mcp_test

import (
	"github.com/qiangli/yoke/mcp"
	"github.com/qiangli/yoke/pkg/ask"
)

func init() {
	mcp.AskDirEnv = ask.DirEnv
	mcp.PendingApprovalsCount = func() (int, error) {
		pending, err := ask.PendingApprovals()
		return len(pending), err
	}
}
