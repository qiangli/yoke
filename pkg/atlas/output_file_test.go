package atlas

import (
	"strings"
	"testing"
)

func TestNamesOutputFile(t *testing.T) {
	for line, want := range map[string]bool{
		"sort f": false, "sort -k1 -r f": false, "sort -": false, "sort -- -o": false,
		"sort -o n f": true, "sort -on f": true, "sort -ro n f": true, "sort f -o n": true, "sort --output=n f": true, "sort --out n f": true, "/usr/bin/sort -o n": true,
		"shuf -n1 f": false, "shuf -o n f": true,
		"uniq": false, "uniq f": false, "uniq -c f": false, "uniq -f 1 f": false, "uniq -cf 1 f": false, "uniq -f1 f": false, "uniq --skip-fields 1 f": false, "uniq - n": true,
		"uniq f n": true, "uniq -c f n": true, "uniq -f 1 f n": true, "uniq -- f n": true, "uniq -- f": false, "uniq f -- n": true,
		"lens -t txt f": false, "lens --since=start --cursor-out=c f": true, "lens --cursor-out c f": true,
		"date": false, "date -u +%s": false, "date -Iseconds": false, "date -ds": false, "date -d yesterday": false, "date -s 1": true, "date -us 1": true, "date --set=1": true,
		"providers": false, "providers tts": false, "providers select tts": true,
		"cat a b": false, "tsort -o x": false,
	} {
		if got := NamesOutputFile(strings.Fields(line)); got != want {
			t.Errorf("%q: %v, want %v", line, got, want)
		}
	}
}
