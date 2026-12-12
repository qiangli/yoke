//go:build linux

package nft

import (
	"github.com/google/nftables"
	"github.com/google/nftables/expr"
	"golang.org/x/sys/unix"
)

var nlMetaKeys = map[string]expr.MetaKey{
	"nfproto": expr.MetaKeyNFPROTO, "l4proto": expr.MetaKeyL4PROTO, "mark": expr.MetaKeyMARK,
	"iifname": expr.MetaKeyIIFNAME, "oifname": expr.MetaKeyOIFNAME,
}

var nlCtKeys = map[string]expr.CtKey{"state": expr.CtKeySTATE, "status": expr.CtKeySTATUS, "mark": expr.CtKeyMARK}

// readNetlinkRule uses the expressions the kernel returned, including for
// rules created by libnftables or by older helpers without private metadata.
func (b *netlinkBackend) readNetlinkRule(r *nftables.Rule, rule *RuleSpec, sets map[string]*SetSpec, anonymous map[string][]Element) {
	for _, e := range r.Exprs {
		x := readNetlinkExpr(e)
		if x == nil {
			rule.Exprs = nil
			return
		}
		if lookup, ok := x.(Lookup); ok {
			if set := sets[lookup.Set]; set != nil && set.Anonymous {
				elements, cached := anonymous[set.Name]
				if !cached {
					var err error
					elements, err = b.GetElements(set)
					if err != nil {
						rule.Exprs = nil
						return
					}
					anonymous[set.Name] = elements
				}
				lookup.Anon = len(rule.AnonSets)
				lookup.Set = ""
				rule.AnonSets = append(rule.AnonSets, &AnonSet{Spec: *set, Elements: elements})
				x = lookup
			}
		}
		rule.Exprs = append(rule.Exprs, x)
	}
}

func readNetlinkExpr(e expr.Any) Expr {
	switch x := e.(type) {
	case *expr.Payload:
		if x.OperationType != expr.PayloadLoad {
			break
		}
		var base string
		switch x.Base {
		case expr.PayloadBaseNetworkHeader:
			base = BaseNetwork
		case expr.PayloadBaseTransportHeader:
			base = BaseTransport
		default:
			break
		}
		if base != "" {
			return Payload{Base: base, Offset: x.Offset, Len: x.Len, DReg: x.DestRegister}
		}
	case *expr.Meta:
		for key, number := range nlMetaKeys {
			if x.Key == number {
				return Meta{Key: key, DReg: x.Register, Set: x.SourceRegister, SReg: x.Register}
			}
		}
	case *expr.Ct:
		for key, number := range nlCtKeys {
			if x.Key == number {
				return Ct{Key: key, DReg: x.Register, Set: x.SourceRegister, SReg: x.Register}
			}
		}
	case *expr.Fib:
		if x.ResultADDRTYPE && !x.FlagMARK && !x.FlagIIF && !x.FlagOIF && !x.FlagPRESENT {
			return Fib{SAddr: x.FlagSADDR, DAddr: x.FlagDADDR, DReg: x.Register}
		}
	case *expr.Numgen:
		if x.Type == unix.NFT_NG_RANDOM && x.Offset == 0 {
			return Numgen{Mod: x.Modulus, DReg: x.Register}
		}
	case *expr.Cmp:
		if x.Op == expr.CmpOpEq {
			return Cmp{Op: "eq", Reg: x.Register, Data: x.Data}
		}
		if x.Op == expr.CmpOpNeq {
			return Cmp{Op: "neq", Reg: x.Register, Data: x.Data}
		}
	case *expr.Bitwise:
		return Bitwise{SReg: x.SourceRegister, DReg: x.DestRegister, Len: x.Len, Mask: x.Mask, Xor: x.Xor}
	case *expr.Lookup:
		return Lookup{SReg: x.SourceRegister, DReg: x.DestRegister, HasDReg: x.IsDestRegSet, Set: x.SetName, Invert: x.Invert}
	case *expr.Dynset:
		if x.Timeout != 0 || x.Invert || len(x.Exprs) != 0 || x.SrcRegData != 0 {
			break
		}
		switch x.Operation {
		case unix.NFT_DYNSET_OP_ADD:
			return Dynset{Op: "add", SReg: x.SrcRegKey, Set: x.SetName}
		case unix.NFT_DYNSET_OP_UPDATE:
			return Dynset{Op: "update", SReg: x.SrcRegKey, Set: x.SetName}
		}
	case *expr.Immediate:
		return Immediate{DReg: x.Register, Data: x.Data}
	case *expr.Verdict:
		for kind, number := range verdictKinds {
			if x.Kind == number {
				return VerdictExpr{Verdict{Kind: kind, Chain: x.Chain}}
			}
		}
	case *expr.NAT:
		if x.Random || x.FullyRandom || x.Persistent || x.Prefix ||
			(x.RegAddrMax != 0 && x.RegAddrMax != x.RegAddrMin) ||
			(x.RegProtoMax != 0 && x.RegProtoMax != x.RegProtoMin) {
			break
		}
		family := FamilyIP
		if x.Family == unix.NFPROTO_IPV6 {
			family = FamilyIP6
		}
		switch x.Type {
		case expr.NATTypeSourceNAT:
			return Nat{Type: "snat", Family: family, RegAddr: x.RegAddrMin, RegProto: x.RegProtoMin}
		case expr.NATTypeDestNAT:
			return Nat{Type: "dnat", Family: family, RegAddr: x.RegAddrMin, RegProto: x.RegProtoMin}
		}
	case *expr.Masq:
		if !x.ToPorts {
			return Masq{FullyRandom: x.FullyRandom, Random: x.Random, Persistent: x.Persistent}
		}
	case *expr.Reject:
		if x.Type == 0 && (x.Code == 3 || x.Code == 4) {
			return Reject{Type: x.Type, Code: x.Code}
		}
	case *expr.Counter:
		return Counter{Packets: x.Packets, Bytes: x.Bytes}
	case *expr.Objref:
		if x.Type == unix.NFT_OBJECT_COUNTER {
			return ObjRef{Name: x.Name}
		}
	}
	return nil
}
