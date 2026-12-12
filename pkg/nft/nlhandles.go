package nft

import (
	"encoding/binary"

	"github.com/mdlayher/netlink"
)

// Kernel nf_tables netlink attribute types carrying the object handles that
// libnftables-json(5) prints as "handle" (NLA_U64). google/nftables'
// Chain, Table and stateful-object types expose no handle, so the kernel
// backend reads them with raw dumps — the same reason decodeSet parses
// NFT_MSG_GETSET itself. Numbers per include/uapi/linux/netfilter/
// nf_tables.h; golang.org/x/sys carries NFTA_CHAIN_HANDLE but not the
// table/object ones yet.
const (
	nftaTableName   = 1
	nftaTableHandle = 4
	nftaChainTable  = 1
	nftaChainHandle = 2
	nftaChainName   = 3
	nftaObjTable    = 1
	nftaObjName     = 2
	nftaObjHandle   = 6
	nftaSetHandle   = 16
)

// decodeChainInfo parses one NFT_MSG_GETCHAIN message body into the parts
// the list output needs. The handle is 0 when the kernel does not send
// NFTA_CHAIN_HANDLE.
func decodeChainInfo(b []byte) (table, name string, handle uint64, err error) {
	ad, err := netlink.NewAttributeDecoder(b)
	if err != nil {
		return "", "", 0, err
	}
	ad.ByteOrder = binary.BigEndian
	for ad.Next() {
		switch ad.Type() {
		case nftaChainTable:
			table = ad.String()
		case nftaChainName:
			name = ad.String()
		case nftaChainHandle:
			handle = ad.Uint64()
		}
	}
	return table, name, handle, ad.Err()
}

// decodeTableInfo parses one NFT_MSG_GETTABLE message body.
func decodeTableInfo(b []byte) (name string, handle uint64, err error) {
	ad, err := netlink.NewAttributeDecoder(b)
	if err != nil {
		return "", 0, err
	}
	ad.ByteOrder = binary.BigEndian
	for ad.Next() {
		switch ad.Type() {
		case nftaTableName:
			name = ad.String()
		case nftaTableHandle:
			handle = ad.Uint64()
		}
	}
	return name, handle, ad.Err()
}

// decodeObjInfo parses one NFT_MSG_GETOBJ message body.
func decodeObjInfo(b []byte) (table, name string, handle uint64, err error) {
	ad, err := netlink.NewAttributeDecoder(b)
	if err != nil {
		return "", "", 0, err
	}
	ad.ByteOrder = binary.BigEndian
	for ad.Next() {
		switch ad.Type() {
		case nftaObjTable:
			table = ad.String()
		case nftaObjName:
			name = ad.String()
		case nftaObjHandle:
			handle = ad.Uint64()
		}
	}
	return table, name, handle, ad.Err()
}
