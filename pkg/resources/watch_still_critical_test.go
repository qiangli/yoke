package resources

import "testing"

func TestStillCritical(t *testing.T) {
	sys := func(usedPct float64) *System {
		total := uint64(100 << 30)
		used := uint64(float64(total) * usedPct / 100)
		return &System{Host: "box", Disks: []Disk{{Mount: "/", TotalBytes: total, UsedBytes: used, FreeBytes: total - used, UsedPercent: usedPct}}}
	}
	cfg := DefaultWatchConfig()
	var ev Event
	for _, e := range NewWatcher(cfg).Observe(sys(97).At, sys(97)) {
		if e.Level == LevelCritical && e.Unit == "percent" {
			ev = e
		}
	}
	if ev.Resource == "" {
		t.Fatal("fixture raised no critical disk alarm")
	}
	if !StillCritical(ev, sys(97)) {
		t.Error("a disk still at 97% used reads as cleared")
	}
	if StillCritical(ev, sys(40)) {
		t.Error("a disk reclaimed to 40% used reads as still critical")
	}
	if !StillCritical(ev, &System{Host: "box"}) {
		t.Error("a sample without the metric must not hide the alarm")
	}
	warn := ev
	warn.Level = LevelWarning
	if StillCritical(warn, sys(97)) {
		t.Error("a warning is not a critical alarm")
	}
}
