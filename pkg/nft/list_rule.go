package nft

import (
	"bytes"
	"encoding/binary"
	"math/bits"
	"slices"
)

type ruleValue struct {
	json any
	typ  DataType
	raw  []byte
	mask []byte
}

func (v ruleValue) literal(t DataType) any {
	if v.json != nil {
		return v.json
	}
	return decodeValue(t, v.raw)
}

func fieldJSON(kind, key string) obj { return obj{kind: obj{"key": key}} }

func matchJSON(left any, op string, right any) obj {
	return obj{"match": obj{"left": left, "op": op, "right": right}}
}

func binaryJSON(op string, left, right any) obj { return obj{op: []any{left, right}} }

// JSON statements consume values assembled by preceding register operations.
// nft's two register numbering schemes alias the same 4-byte words.
func registerWord(reg uint32) uint32 {
	if reg >= reg32Base {
		return reg - reg32Base
	}
	return (reg - 1) * 4
}

func ruleStatements(r RuleSpec) []any {
	out := make([]any, 0)
	regs := make(map[uint32]ruleValue)
	get := func(reg uint32) ruleValue { return regs[registerWord(reg)] }
	put := func(reg uint32, v ruleValue) { regs[registerWord(reg)] = v }
	emit := func(s obj) {
		out = append(out, s)
		clear(regs)
	}
	key := func(reg uint32) any {
		var fields []any
		for word := registerWord(reg); ; {
			v, ok := regs[word]
			if !ok || v.json == nil || v.typ.Len == 0 {
				break
			}
			fields = append(fields, v.json)
			word += uint32(padLen(v.typ.Len) / 4)
		}
		switch len(fields) {
		case 0:
			return nil
		case 1:
			return fields[0]
		default:
			return obj{"concat": fields}
		}
	}

	transport := "th"
	for i, e := range r.Exprs {
		switch x := e.(type) {
		case Payload:
			v, ok := payloadJSON(x, transport)
			if !ok {
				return nil
			}
			put(x.DReg, v)
			transport = "th"
		case Meta:
			field := fieldJSON("meta", x.Key)
			if x.Set {
				emit(obj{"mangle": obj{"key": field, "value": get(x.SReg).literal(dataTypes["mark"])}})
				continue
			}
			var typ DataType
			switch x.Key {
			case "nfproto":
				typ = DataType{"nf_proto", 1}
			case "l4proto":
				typ = dataTypes["inet_proto"]
			case "iifname", "oifname":
				typ = dataTypes["ifname"]
			case "mark":
				typ = dataTypes["mark"]
			default:
				return nil
			}
			put(x.DReg, ruleValue{json: field, typ: typ})
		case Ct:
			field := fieldJSON("ct", x.Key)
			if x.Set {
				emit(obj{"mangle": obj{"key": field, "value": get(x.SReg).literal(dataTypes["mark"])}})
				continue
			}
			typ := dataTypes["mark"]
			if x.Key != "mark" {
				typ = DataType{"ct_" + x.Key, 4}
			}
			put(x.DReg, ruleValue{json: field, typ: typ})
		case Fib:
			flags := make([]string, 0, 2)
			if x.SAddr {
				flags = append(flags, "saddr")
			}
			if x.DAddr {
				flags = append(flags, "daddr")
			}
			put(x.DReg, ruleValue{json: obj{"fib": obj{"result": "type", "flags": flags}}, typ: DataType{"fib_addrtype", 4}})
		case Numgen:
			put(x.DReg, ruleValue{json: obj{"numgen": obj{"mode": "random", "mod": x.Mod}}, typ: dataTypes["integer"]})
		case Bitwise:
			v := get(x.SReg)
			if v.json == nil || len(x.Mask) != int(x.Len) || len(x.Xor) != int(x.Len) {
				return nil
			}
			switch v.typ.Name {
			case "ipv4_addr", "ipv6_addr", "ct_state", "ct_status":
				if !zeroBytes(x.Xor) {
					return nil
				}
				v.mask = x.Mask
			case "mark", "integer":
				if x.Len != 4 {
					return nil
				}
				mask, xor := binary.NativeEndian.Uint32(x.Mask), binary.NativeEndian.Uint32(x.Xor)
				switch {
				case xor == 0:
					v.json = binaryJSON("&", v.json, mask)
				case mask == ^xor:
					v.json = binaryJSON("|", v.json, xor)
				case mask == ^uint32(0):
					v.json = binaryJSON("^", v.json, xor)
				default:
					v.json = binaryJSON("^", binaryJSON("&", v.json, mask), xor)
				}
			default:
				return nil
			}
			put(x.DReg, v)
		case Cmp:
			v := get(x.Reg)
			if v.json == nil {
				return nil
			}
			// Dependencies used to interpret the immediately following payload
			// appear in JSON as the payload's protocol.
			if x.Op == "eq" && len(x.Data) == 1 && i+2 < len(r.Exprs) {
				if p, ok := r.Exprs[i+1].(Payload); ok {
					proto := protoNames[x.Data[0]]
					if v.typ.Name == "inet_proto" && p.Base == BaseTransport && (proto == "tcp" || proto == "udp" || proto == "sctp") {
						transport = proto
						delete(regs, registerWord(x.Reg))
						continue
					}
					pv, known := payloadJSON(p, "th")
					if v.typ.Name == "nf_proto" && known && usesPayload(r.Exprs[i+2], p.DReg) &&
						((pv.typ.Name == "ipv4_addr" && x.Data[0] == nfprotoNumbers["ipv4"]) ||
							(pv.typ.Name == "ipv6_addr" && x.Data[0] == nfprotoNumbers["ipv6"])) {
						delete(regs, registerWord(x.Reg))
						continue
					}
				}
			}
			s := compareJSON(v, x)
			if s == nil {
				return nil
			}
			emit(s)
		case Lookup:
			left := key(x.SReg)
			if left == nil {
				return nil
			}
			var right any = "@" + x.Set
			if x.Set == "" {
				if x.Anon < 0 || x.Anon >= len(r.AnonSets) {
					return nil
				}
				a := r.AnonSets[x.Anon]
				right = obj{"set": elemsJSON(&a.Spec, a.Elements)}
			}
			switch {
			case x.HasDReg && x.DReg == regVerdict:
				emit(obj{"vmap": obj{"key": left, "data": right}})
			case x.HasDReg:
				clear(regs)
				put(x.DReg, ruleValue{json: obj{"map": obj{"key": left, "data": right}}})
			case x.Invert:
				emit(matchJSON(left, "!=", right))
			default:
				emit(matchJSON(left, "==", right))
			}
		case Dynset:
			elem := key(x.SReg)
			if elem == nil {
				return nil
			}
			emit(obj{"set": obj{"op": x.Op, "elem": elem, "set": "@" + x.Set}})
		case Immediate:
			put(x.DReg, ruleValue{raw: x.Data})
		case VerdictExpr:
			emit(verdictJSON(&x.Verdict))
		case Nat:
			addr := get(x.RegAddr)
			if addr.json == nil && len(addr.raw) == 0 {
				return nil
			}
			fam := x.Family
			if fam == FamilyInet {
				fam = FamilyIP
			}
			typ := dataTypes["ipv4_addr"]
			if fam == FamilyIP6 {
				typ = dataTypes["ipv6_addr"]
			}
			nat := obj{"addr": addr.literal(typ)}
			if r.Family == FamilyInet {
				nat["family"] = fam
			}
			if x.RegProto != 0 && addr.json == nil {
				nat["port"] = get(x.RegProto).literal(dataTypes["inet_service"])
			}
			emit(obj{x.Type: nat})
		case Masq:
			var flags []string
			if x.Random {
				flags = append(flags, "random")
			}
			if x.FullyRandom {
				flags = append(flags, "fully-random")
			}
			if x.Persistent {
				flags = append(flags, "persistent")
			}
			var options any
			if len(flags) > 0 {
				options = obj{"flags": flags}
			}
			emit(obj{"masquerade": options})
		case Reject:
			emit(obj{"reject": nil})
		case Counter:
			emit(obj{"counter": obj{"packets": x.Packets, "bytes": x.Bytes}})
		case ObjRef:
			emit(obj{"counter": x.Name})
		default:
			return nil
		}
	}
	return out
}

func payloadJSON(p Payload, transport string) (ruleValue, bool) {
	var protocol, field, typ string
	switch {
	case p.Base == BaseNetwork && p.Len == 4 && (p.Offset == 12 || p.Offset == 16):
		protocol, field, typ = "ip", "saddr", "ipv4_addr"
		if p.Offset == 16 {
			field = "daddr"
		}
	case p.Base == BaseNetwork && p.Len == 16 && (p.Offset == 8 || p.Offset == 24):
		protocol, field, typ = "ip6", "saddr", "ipv6_addr"
		if p.Offset == 24 {
			field = "daddr"
		}
	case p.Base == BaseTransport && p.Len == 2 && (p.Offset == 0 || p.Offset == 2):
		protocol, field, typ = transport, "sport", "inet_service"
		if p.Offset == 2 {
			field = "dport"
		}
	default:
		return ruleValue{}, false
	}
	return ruleValue{json: obj{"payload": obj{"protocol": protocol, "field": field}}, typ: dataTypes[typ]}, true
}

func compareJSON(v ruleValue, c Cmp) obj {
	op := c.Op
	if op == "eq" {
		op = "=="
	} else if op == "neq" {
		op = "!="
	}
	right := decodeValue(v.typ, c.Data)
	switch v.typ.Name {
	case "ipv4_addr", "ipv6_addr":
		if v.mask != nil {
			length := 0
			for _, b := range v.mask {
				length += bits.OnesCount8(b)
			}
			if !bytes.Equal(v.mask, prefixMask(len(v.mask), length)) {
				return nil
			}
			right = obj{"prefix": obj{"addr": right, "len": length}}
		}
	case "ifname":
		if len(c.Data) < v.typ.Len && !bytes.HasSuffix(c.Data, []byte{0}) {
			right = right.(string) + "*"
		}
	case "fib_addrtype":
		if len(c.Data) != 4 {
			return nil
		}
		for name, n := range fibTypes {
			if n == binary.NativeEndian.Uint32(c.Data) {
				right = name
				break
			}
		}
	case "ct_state", "ct_status":
		if len(v.mask) != 4 || !zeroBytes(c.Data) {
			return nil
		}
		names := ctStates
		if v.typ.Name == "ct_status" {
			names = ctStatuses
		}
		mask := binary.NativeEndian.Uint32(v.mask)
		var values []string
		for name, n := range names {
			if mask&n != 0 {
				values = append(values, name)
				mask &^= n
			}
		}
		if mask != 0 || len(values) == 0 {
			return nil
		}
		slices.Sort(values)
		right = values
		if len(values) == 1 {
			right = values[0]
		}
		if op == "!=" {
			op = "in"
		} else {
			op = "!="
		}
	}
	return matchJSON(v.json, op, right)
}

func zeroBytes(data []byte) bool {
	for _, b := range data {
		if b != 0 {
			return false
		}
	}
	return true
}

// An address selector can compile without a comparison (for example, /0).
// In that case the family guard still restricts the rule on its own.
func usesPayload(next Expr, reg uint32) bool {
	switch x := next.(type) {
	case Cmp:
		return registerWord(x.Reg) == registerWord(reg)
	case Bitwise:
		return registerWord(x.SReg) == registerWord(reg)
	case Lookup:
		return registerWord(x.SReg) == registerWord(reg)
	case Dynset:
		return registerWord(x.SReg) == registerWord(reg)
	case Payload, Meta, Ct:
		// More loads can follow when assembling a concatenation.
		return true
	default:
		return false
	}
}
