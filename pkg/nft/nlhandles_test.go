package nft

import (
	"encoding/binary"
	"testing"

	"github.com/mdlayher/netlink"
)

func marshalAttrs(t *testing.T, attrs ...netlink.Attribute) []byte {
	t.Helper()
	b, err := netlink.MarshalAttributes(attrs)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// `nft -j list` prints the kernel handles for tables, chains, sets,
// counters and rules (libnftables-json(5): "handle": NUMBER). The kernel
// backend overlays these raw-dump decoders onto the upstream structs,
// which do not surface handles; a chain whose handle decoded as 0 printed
// `"handle":0` in list output.
func TestDecodeChainInfo(t *testing.T) {
	b := marshalAttrs(t,
		netlink.Attribute{Type: nftaChainTable, Data: []byte("t\x00")},
		netlink.Attribute{Type: nftaChainName, Data: []byte("input\x00")},
		netlink.Attribute{Type: nftaChainHandle, Data: binary.BigEndian.AppendUint64(nil, 17)},
	)
	table, name, handle, err := decodeChainInfo(b)
	if err != nil || table != "t" || name != "input" || handle != 17 {
		t.Fatalf("decodeChainInfo = %q %q %d, %v", table, name, handle, err)
	}
	// Without the attribute (older kernel) the handle stays 0, not an error.
	b = marshalAttrs(t, netlink.Attribute{Type: nftaChainName, Data: []byte("input\x00")})
	if _, _, handle, err = decodeChainInfo(b); err != nil || handle != 0 {
		t.Fatalf("absent handle = %d, %v", handle, err)
	}
}

func TestDecodeTableInfo(t *testing.T) {
	b := marshalAttrs(t,
		netlink.Attribute{Type: nftaTableName, Data: []byte("t\x00")},
		netlink.Attribute{Type: nftaTableHandle, Data: binary.BigEndian.AppendUint64(nil, 5)},
	)
	name, handle, err := decodeTableInfo(b)
	if err != nil || name != "t" || handle != 5 {
		t.Fatalf("decodeTableInfo = %q %d, %v", name, handle, err)
	}
}

func TestDecodeObjInfo(t *testing.T) {
	b := marshalAttrs(t,
		netlink.Attribute{Type: nftaObjTable, Data: []byte("t\x00")},
		netlink.Attribute{Type: nftaObjName, Data: []byte("ctr\x00")},
		netlink.Attribute{Type: nftaObjHandle, Data: binary.BigEndian.AppendUint64(nil, 23)},
	)
	table, name, handle, err := decodeObjInfo(b)
	if err != nil || table != "t" || name != "ctr" || handle != 23 {
		t.Fatalf("decodeObjInfo = %q %q %d, %v", table, name, handle, err)
	}
}
