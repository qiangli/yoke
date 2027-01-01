package team

import (
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var unbiasedTime = windows.NewLazySystemDLL("kernel32.dll").NewProc("QueryUnbiasedInterruptTime")

func awakeTime() (time.Duration, error) {
	var ticks uint64
	ok, _, e := unbiasedTime.Call(uintptr(unsafe.Pointer(&ticks)))
	if ok == 0 {
		return 0, e
	}
	return time.Duration(ticks) * 100 * time.Nanosecond, nil
}
