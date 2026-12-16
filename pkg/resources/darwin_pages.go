package resources

// darwinAvailablePages estimates available bytes when the kernel pressure
// level is unavailable. Counters can overlap, so cap the estimate at RAM.
func darwinAvailablePages(total, pageSize uint64, read func(string) int) uint64 {
	var pages uint64
	for _, name := range []string{"vm.page_free_count", "vm.page_speculative_count", "vm.page_inactive_count", "vm.page_purgeable_count"} {
		if n := read(name); n > 0 {
			pages += uint64(n)
		}
	}
	return min(total, pages*pageSize)
}
