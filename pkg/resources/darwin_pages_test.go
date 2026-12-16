package resources

import "testing"

func TestDarwinAvailablePages(t *testing.T) {
	counters := map[string]int{"vm.page_free_count": 6400, "vm.page_speculative_count": 12, "vm.page_inactive_count": 500000, "vm.page_purgeable_count": 1500}
	read := func(name string) int { return counters[name] }
	const page = 16384
	if got := darwinAvailablePages(24<<30, page, read); got != 507912*page {
		t.Fatalf("available bytes %d", got)
	}
	counters["vm.page_purgeable_count"] = -1
	if got := darwinAvailablePages(24<<30, page, read); got != 506412*page {
		t.Fatalf("missing counter: %d", got)
	}
	if got := darwinAvailablePages(4<<30, page, read); got != 4<<30 {
		t.Fatalf("exceeds RAM: %d", got)
	}
}
