package src

import "github.com/qiangli/yoke/pkg/src/starter"

const commitOverrideEnv = starter.CommitOverrideEnv

// ReleaseCommit returns the running binary's release pin.
func ReleaseCommit() string { return starter.ReleaseCommit() }
