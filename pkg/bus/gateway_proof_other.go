//go:build !linux && !darwin

package bus

import "os"

func newRecordSocketPair() (*os.File, *os.File, error) { return nil, nil, errNoRecordSocket }

func parentMadeSocket(*os.File) bool { return false }
