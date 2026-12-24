//go:build linux

package nft

import (
	"encoding/binary"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
)

func TestListRuleFromNetlinkWithoutUserdata(t *testing.T) {
	// Netlink may use either register numbering scheme for the same word.
	// The rule has the same mask that netavark's postrouting check looks for.
	wire := &nftables.Rule{
		Handle: 123,
		Exprs: []expr.Any{
			&expr.Meta{Key: expr.MetaKeyMARK, Register: reg1},
			&expr.Bitwise{SourceRegister: reg32Base, DestRegister: reg32Base, Len: 4, Mask: binary.NativeEndian.AppendUint32(nil, 8192), Xor: make([]byte, 4)},
			&expr.Cmp{Op: expr.CmpOpEq, Register: reg1, Data: binary.NativeEndian.AppendUint32(nil, 8192)},
			&expr.Masq{},
		},
	}
	rule := RuleSpec{Family: FamilyInet, Table: "netavark", Chain: "POSTROUTING", Handle: wire.Handle}
	(&netlinkBackend{}).readNetlinkRule(wire, &rule, nil, nil)
	got, err := json.Marshal(ruleObj(rule))
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"chain":"POSTROUTING","expr":[{"match":{"left":{"&":[{"meta":{"key":"mark"}},8192]},"op":"==","right":8192}},{"masquerade":null}],"family":"inet","handle":123,"table":"netavark"}`
	// Compare decoded values so json.Marshal's HTML escaping of "&" as "\u0026"
	// does not cause a spurious text mismatch.
	var gotVal, wantVal any
	if err := json.Unmarshal(got, &gotVal); err != nil {
		t.Fatalf("unmarshal got: %v\n%s", err, got)
	}
	if err := json.Unmarshal([]byte(want), &wantVal); err != nil {
		t.Fatalf("unmarshal want: %v", err)
	}
	if !reflect.DeepEqual(gotVal, wantVal) {
		t.Fatalf("rule = %s, want %s", got, want)
	}
}
