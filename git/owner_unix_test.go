//go:build unix

package git

import "testing"

func TestOwnershipSudo(t *testing.T) {
	for _, tc := range []struct {
		owner     uint32
		effective int
		sudo      string
		want      bool
	}{
		{0, 0, "123", true}, {123, 0, "123", true}, {123, 123, "999", true}, {123, 234, "123", false},
		{123, 0, "123x", false}, {123, 0, "", false}, {123, 0, "4294967419", false},
	} {
		if ownsUID(tc.owner, tc.effective, tc.sudo) != tc.want {
			t.Errorf("%+v", tc)
		}
	}
}
