package nft

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/big"
	"math/bits"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ListText renders the selected objects in nft(8)'s text format (the
// default `nft list …` output, which is itself valid `nft -f` input).
// It mirrors ListJSON's selector: table, chain, set, map, counters and
// ruleset, with Terse omitting set elements and Handle adding the
// " # handle N" suffixes that `-a` adds.
func ListText(b Backend, a ListArgs) ([]byte, error) {
	switch a.What {
	case "table":
		st, err := b.GetTable(a.Family, a.Table)
		if err != nil {
			return nil, err
		}
		return []byte(renderTableText(b, st, a, nil, nil, false)), nil
	case "chain":
		st, err := b.GetTable(a.Family, a.Table)
		if err != nil {
			return nil, err
		}
		found := false
		for _, c := range st.Chains {
			if c.Name == a.Name {
				found = true
			}
		}
		if !found {
			return nil, notFound("chain %s", a.Name)
		}
		name := a.Name
		return []byte(renderTableText(b, st, a, &name, nil, false)), nil
	case "set", "map":
		s, err := b.GetSet(a.Family, a.Table, a.Name)
		if err != nil {
			return nil, err
		}
		if s.IsMap() != (a.What == "map") {
			return nil, notFound("%s %s", a.What, a.Name)
		}
		st, err := b.GetTable(a.Family, a.Table)
		if err != nil {
			return nil, err
		}
		name := a.Name
		return []byte(renderTableText(b, st, a, nil, &name, false)), nil
	case "counters":
		st, err := b.GetTable(a.Family, a.Table)
		if err != nil {
			return nil, err
		}
		return []byte(renderTableText(b, st, a, nil, nil, true)), nil
	case "ruleset":
		refs, err := b.ListTables()
		if err != nil {
			return nil, err
		}
		var blocks []string
		for _, r := range refs {
			if a.Family != "" && r.Family != a.Family {
				continue
			}
			st, err := b.GetTable(r.Family, r.Name)
			if err != nil {
				return nil, err
			}
			blocks = append(blocks, renderTableText(b, st, a, nil, nil, false))
		}
		if len(blocks) == 0 {
			return []byte{}, nil
		}
		return []byte(strings.Join(blocks, "\n")), nil
	default:
		return nil, fmt.Errorf("unsupported: list %s", a.What)
	}
}

// handleSuffix is the `-a` marker: " # handle N".
func handleSuffix(h uint64, show bool) string {
	if !show {
		return ""
	}
	return fmt.Sprintf(" # handle %d", h)
}

// renderTableText prints one table block. chainFilter/setFilter restrict
// it to a single chain or set (for `list chain` / `list set`); countersOnly
// restricts it to counters (for `list counters table`).
func renderTableText(b Backend, st *TableState, a ListArgs, chainFilter, setFilter *string, countersOnly bool) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("table %s %s {%s\n", st.Family, st.Name, handleSuffix(st.Handle, a.Handle)))
	if st.Comment != "" && chainFilter == nil && setFilter == nil && !countersOnly {
		sb.WriteString(fmt.Sprintf("\tcomment %s\n", strconv.Quote(st.Comment)))
	}
	// Real nft indents one TAB per level and separates consecutive
	// objects inside a table with one blank line.
	wroteObject := false
	sep := func() {
		if wroteObject {
			sb.WriteString("\n")
		}
		wroteObject = true
	}
	// Sets/maps first, then counters, then chains (nft's text order).
	if !countersOnly && chainFilter == nil {
		for i := range st.Sets {
			if setFilter != nil && st.Sets[i].Name != *setFilter {
				continue
			}
			sep()
			s := st.Sets[i]
			writeSetBlock(&sb, b, &s, a)
		}
	}
	if chainFilter == nil && setFilter == nil {
		for _, c := range st.Counters {
			sep()
			writeCounterBlock(&sb, c, a)
		}
	}
	if !countersOnly && setFilter == nil {
		byChain := map[string][]RuleSpec{}
		for _, r := range st.Rules {
			byChain[r.Chain] = append(byChain[r.Chain], r)
		}
		for _, ch := range st.Chains {
			if chainFilter != nil && ch.Name != *chainFilter {
				continue
			}
			sep()
			writeChainBlock(&sb, ch, byChain[ch.Name], a)
		}
	}
	sb.WriteString("}\n")
	return sb.String()
}

func typeText(keys, data []DataType) string {
	parts := make([]string, len(keys))
	for i, t := range keys {
		parts[i] = t.Name
	}
	s := strings.Join(parts, " . ")
	if data != nil {
		ds := make([]string, len(data))
		for i, t := range data {
			ds[i] = t.Name
		}
		s += " : " + strings.Join(ds, " . ")
	}
	return s
}

func flagsText(s *SetSpec) string {
	var f []string
	if s.Constant {
		f = append(f, "constant")
	}
	if s.Interval {
		f = append(f, "interval")
	}
	if s.HasTimeout {
		f = append(f, "timeout")
	}
	if s.Dynamic {
		f = append(f, "dynamic")
	}
	return strings.Join(f, ", ")
}

func durationText(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	sec := int64(d.Seconds())
	days := sec / 86400
	sec %= 86400
	hours := sec / 3600
	sec %= 3600
	mins := sec / 60
	secs := sec % 60
	var sb strings.Builder
	if days > 0 {
		fmt.Fprintf(&sb, "%dd", days)
	}
	if hours > 0 {
		fmt.Fprintf(&sb, "%dh", hours)
	}
	if mins > 0 {
		fmt.Fprintf(&sb, "%dm", mins)
	}
	if secs > 0 || sb.Len() == 0 {
		fmt.Fprintf(&sb, "%ds", secs)
	}
	return sb.String()
}

func writeSetBlock(sb *strings.Builder, b Backend, s *SetSpec, a ListArgs) {
	kind := "set"
	if s.IsMap() {
		kind = "map"
	}
	sb.WriteString(fmt.Sprintf("\t%s %s {%s\n", kind, s.Name, handleSuffix(s.Handle, a.Handle)))
	sb.WriteString(fmt.Sprintf("\t\ttype %s\n", typeText(s.Keys, s.Data)))
	if f := flagsText(s); f != "" {
		sb.WriteString(fmt.Sprintf("\t\tflags %s\n", f))
	}
	if s.Timeout > 0 {
		sb.WriteString(fmt.Sprintf("\t\ttimeout %s\n", durationText(s.Timeout)))
	}
	if s.Comment != "" {
		sb.WriteString(fmt.Sprintf("\t\tcomment %s\n", strconv.Quote(s.Comment)))
	}
	if !a.Terse {
		if els, err := b.GetElements(s); err == nil && len(els) > 0 {
			sb.WriteString(fmt.Sprintf("\t\telements = { %s }\n", elementsText(s, els)))
		}
	}
	sb.WriteString("\t}\n")
}

func writeCounterBlock(sb *strings.Builder, c CounterSpec, a ListArgs) {
	sb.WriteString(fmt.Sprintf("\tcounter name %s {%s\n", c.Name, handleSuffix(c.Handle, a.Handle)))
	sb.WriteString(fmt.Sprintf("\t\tpackets %d bytes %d\n", c.Packets, c.Bytes))
	if c.Comment != "" {
		sb.WriteString(fmt.Sprintf("\t\tcomment %s\n", strconv.Quote(c.Comment)))
	}
	sb.WriteString("\t}\n")
}

// priorityText renders chain priorities the way nft does by default:
// well-known names for standard values, numbers otherwise.
func priorityText(p int32) string {
	switch p {
	case -300:
		return "raw"
	case -150:
		return "mangle"
	case -100:
		return "dstnat"
	case 0:
		return "filter"
	case 50:
		return "security"
	case 100:
		return "srcnat"
	}
	return strconv.FormatInt(int64(p), 10)
}

func writeChainBlock(sb *strings.Builder, ch ChainSpec, rules []RuleSpec, a ListArgs) {
	sb.WriteString(fmt.Sprintf("\tchain %s {%s\n", ch.Name, handleSuffix(ch.Handle, a.Handle)))
	if ch.Type != "" {
		policy := ch.Policy
		if policy == "" {
			policy = "accept"
		}
		line := fmt.Sprintf("\t\ttype %s hook %s", ch.Type, ch.Hook)
		if ch.Device != "" {
			line += fmt.Sprintf(" device %s", strconv.Quote(ch.Device))
		}
		line += fmt.Sprintf(" priority %s; policy %s;", priorityText(ch.Priority), policy)
		sb.WriteString(line + "\n")
	}
	if ch.Comment != "" {
		sb.WriteString(fmt.Sprintf("\t\tcomment %s\n", strconv.Quote(ch.Comment)))
	}
	for _, r := range rules {
		txt := ruleText(r) // never empty; see ruleText
		line := "\t\t" + txt
		if r.Comment != "" {
			line += " comment " + strconv.Quote(r.Comment)
		}
		line += handleSuffix(r.Handle, a.Handle)
		sb.WriteString(line + "\n")
	}
	sb.WriteString("\t}\n")
}

// textVal is a register value while rendering a rule: its left-hand text
// plus the type/raw/mask data comparisons need.
type textVal struct {
	left     string // e.g. "ip saddr", "meta mark", "ct state"
	typ      DataType
	raw      []byte // Immediate data
	mask     []byte // prefix / ct-state mask
	hasBin   bool   // mark/integer bitwise seen
	binMask  uint32
	binXor   uint32
	mapKey   string // for NAT map lookups: key text
	mapRight string // for NAT map lookups: "@set" or "{ ... }"
	isMap    bool
}

func payloadText(p Payload, transport string) (textVal, bool) {
	switch {
	case p.Base == BaseNetwork && p.Len == 4 && (p.Offset == 12 || p.Offset == 16):
		field := "saddr"
		if p.Offset == 16 {
			field = "daddr"
		}
		return textVal{left: "ip " + field, typ: dataTypes["ipv4_addr"]}, true
	case p.Base == BaseNetwork && p.Len == 16 && (p.Offset == 8 || p.Offset == 24):
		field := "saddr"
		if p.Offset == 24 {
			field = "daddr"
		}
		return textVal{left: "ip6 " + field, typ: dataTypes["ipv6_addr"]}, true
	case p.Base == BaseTransport && p.Len == 2 && (p.Offset == 0 || p.Offset == 2):
		field := "sport"
		if p.Offset == 2 {
			field = "dport"
		}
		return textVal{left: transport + " " + field, typ: dataTypes["inet_service"]}, true
	default:
		return textVal{}, false
	}
}

func fibName(n uint32) (string, bool) {
	for name, v := range fibTypes {
		if v == n {
			return name, true
		}
	}
	return "", false
}

// compareText formats "left <op> right" (or the op-less forms nft uses for
// ct state, fib and set lookups). It reports false for unsupported shapes.
func compareText(v textVal, c Cmp) (string, bool) {
	op := "=="
	if c.Op == "neq" {
		op = "!="
	}
	// mark/integer "and" matches (Bitwise + Cmp).
	if v.hasBin && (v.typ.Name == "mark" || v.typ.Name == "integer") && v.binXor == 0 {
		mask := v.binMask
		val := binaryNativeUint32(c.Data)
		return fmt.Sprintf("%s and %s %s %s", v.left, hexOrDec(v.typ, mask), op, hexOrDec(v.typ, val)), true
	}
	// nft omits == in text matches: "tcp dport 22", "ip saddr 10.0.0.0/8".
	match := func(right string) string {
		if op == "==" {
			return v.left + " " + right
		}
		return v.left + " != " + right
	}
	switch v.typ.Name {
	case "ipv4_addr", "ipv6_addr":
		right := scalarText(v.typ, c.Data)
		if v.mask != nil {
			length := 0
			for _, b := range v.mask {
				length += bits.OnesCount8(b)
			}
			if !bytes.Equal(v.mask, prefixMask(len(v.mask), length)) {
				return "", false
			}
			right = scalarText(v.typ, c.Data) + "/" + strconv.Itoa(length)
		}
		return match(right), true
	case "ifname":
		s := strings.TrimRight(string(c.Data), "\x00")
		// A stored prefix (no NUL terminator) is a "*" match.
		if len(c.Data) < v.typ.Len && !bytes.HasSuffix(c.Data, []byte{0}) {
			s += "*"
		}
		return match(strconv.Quote(s)), true
	case "fib_addrtype":
		if len(c.Data) != 4 {
			return "", false
		}
		n := binaryNativeUint32(c.Data)
		name, ok := fibName(n)
		if !ok {
			return "", false
		}
		// The ==/!= is folded into the value: "fib daddr type local".
		if op == "!=" {
			return v.left + " != " + name, true
		}
		return v.left + " " + name, true
	case "ct_state", "ct_status":
		if len(v.mask) != 4 || !zeroBytes(c.Data) {
			return "", false
		}
		names := ctStates
		if v.typ.Name == "ct_status" {
			names = ctStatuses
		}
		mask := binaryNativeUint32(v.mask)
		var values []string
		for name, n := range names {
			if mask&n != 0 {
				values = append(values, name)
				mask &^= n
			}
		}
		if mask != 0 || len(values) == 0 {
			return "", false
		}
		slices.Sort(values)
		joined := strings.Join(values, ",")
		// A bitmask test with "neq 0" is membership ("ct state new");
		// "eq 0" is its complement.
		if op == "!=" {
			return v.left + " " + joined, true
		}
		return v.left + " != " + joined, true
	case "nf_proto":
		return match(scalarText(v.typ, c.Data)), true
	case "inet_proto":
		return match(scalarText(v.typ, c.Data)), true
	case "mark", "integer":
		return match(scalarText(v.typ, c.Data)), true
	case "inet_service":
		// Port ranges arrive as a Lookup, not a Cmp; a plain port is decimal.
		return match(scalarText(v.typ, c.Data)), true
	default:
		return "", false
	}
}

func hexOrDec(t DataType, n uint32) string {
	if t.Name == "mark" {
		return fmt.Sprintf("0x%x", n)
	}
	return strconv.FormatUint(uint64(n), 10)
}

func binaryNativeUint32(b []byte) uint32 {
	if len(b) != 4 {
		return 0
	}
	return binary.NativeEndian.Uint32(b)
}

// ruleText renders one rule's statements as nft text ("tcp dport 22 accept").
// It returns "" for shapes outside the modelled subset; writeChainBlock
// keeps such rules visible rather than silently dropping them.
func ruleText(r RuleSpec) string {
	out, ok := ruleTextStrict(r)
	if !ok {
		// Fall back to the JSON statements' text form is out of scope for
		// the modelled subset; keep a visible marker so the rule is not
		// silently lost. Strict mode is checked by tests.
		return fmt.Sprintf("/* unsupported rule handle %d */", r.Handle)
	}
	return out
}

func ruleTextStrict(r RuleSpec) (string, bool) {
	var stmts []string
	regs := map[uint32]textVal{}
	get := func(reg uint32) textVal { return regs[registerWord(reg)] }
	put := func(reg uint32, v textVal) { regs[registerWord(reg)] = v }
	emit := func(s string) {
		stmts = append(stmts, s)
		regs = map[uint32]textVal{}
	}
	keyText := func(reg uint32) (string, bool) {
		var fields []string
		for word := registerWord(reg); ; {
			v, ok := regs[word]
			if !ok || v.left == "" {
				break
			}
			fields = append(fields, v.left)
			word += uint32(padLen(v.typ.Len) / 4)
		}
		if len(fields) == 0 {
			return "", false
		}
		return strings.Join(fields, " . "), true
	}
	transport := "th"
	for i, e := range r.Exprs {
		switch x := e.(type) {
		case Payload:
			v, ok := payloadText(x, transport)
			if !ok {
				return "", false
			}
			put(x.DReg, v)
			transport = "th"
		case Meta:
			// nft prints iifname/oifname without "meta".
			left := "meta " + x.Key
			if x.Key == "iifname" || x.Key == "oifname" {
				left = x.Key
			}
			if x.Set {
				dest := "meta mark"
				if x.Key != "mark" {
					return "", false
				}
				s, ok := mangleText(dest, get(x.SReg))
				if !ok {
					return "", false
				}
				emit(s)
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
				return "", false
			}
			put(x.DReg, textVal{left: left, typ: typ})
		case Ct:
			left := "ct " + x.Key
			if x.Set {
				if x.Key != "mark" {
					return "", false
				}
				s, ok := mangleText("ct mark", get(x.SReg))
				if !ok {
					return "", false
				}
				emit(s)
				continue
			}
			typ := dataTypes["mark"]
			if x.Key != "mark" {
				typ = DataType{"ct_" + x.Key, 4}
			}
			put(x.DReg, textVal{left: left, typ: typ})
		case Fib:
			left := "fib saddr type"
			field := "saddr"
			if x.DAddr && !x.SAddr {
				left = "fib daddr type"
				field = "daddr"
			}
			_ = field
			put(x.DReg, textVal{left: left, typ: DataType{"fib_addrtype", 4}})
		case Numgen:
			put(x.DReg, textVal{left: fmt.Sprintf("numgen random mod %d", x.Mod), typ: dataTypes["integer"]})
		case Bitwise:
			v := get(x.SReg)
			if v.left == "" || len(x.Mask) != int(x.Len) || len(x.Xor) != int(x.Len) {
				return "", false
			}
			switch v.typ.Name {
			case "ipv4_addr", "ipv6_addr", "ct_state", "ct_status":
				if !zeroBytes(x.Xor) {
					return "", false
				}
				v.mask = x.Mask
			case "mark", "integer":
				if x.Len != 4 {
					return "", false
				}
				v.hasBin = true
				v.binMask = binaryNativeUint32(x.Mask)
				v.binXor = binaryNativeUint32(x.Xor)
			default:
				return "", false
			}
			put(x.DReg, v)
		case Cmp:
			v := get(x.Reg)
			if v.left == "" {
				return "", false
			}
			// Dependencies are folded into the payload's protocol.
			if x.Op == "eq" && len(x.Data) == 1 && i+2 < len(r.Exprs) {
				if p, ok := r.Exprs[i+1].(Payload); ok {
					proto := protoNames[x.Data[0]]
					if v.typ.Name == "inet_proto" && p.Base == BaseTransport && (proto == "tcp" || proto == "udp" || proto == "sctp") {
						transport = proto
						delete(regs, registerWord(x.Reg))
						continue
					}
					pv, known := payloadText(p, "th")
					if v.typ.Name == "nf_proto" && known && usesPayload(r.Exprs[i+2], p.DReg) &&
						((pv.typ.Name == "ipv4_addr" && x.Data[0] == nfprotoNumbers["ipv4"]) ||
							(pv.typ.Name == "ipv6_addr" && x.Data[0] == nfprotoNumbers["ipv6"])) {
						delete(regs, registerWord(x.Reg))
						continue
					}
				}
			}
			s, ok := compareText(v, x)
			if !ok {
				return "", false
			}
			emit(s)
		case Lookup:
			left, ok := keyText(x.SReg)
			if !ok {
				return "", false
			}
			right := "@" + x.Set
			anon := (*AnonSet)(nil)
			if x.Set == "" {
				if x.Anon < 0 || x.Anon >= len(r.AnonSets) {
					return "", false
				}
				anon = r.AnonSets[x.Anon]
				right = "{ " + elementsText(&anon.Spec, anon.Elements) + " }"
			}
			switch {
			case x.HasDReg && x.DReg == regVerdict:
				emit(left + " vmap " + right)
			case x.HasDReg:
				clear(regs)
				put(x.DReg, textVal{left: "", typ: DataType{"", 0}, mapKey: left, mapRight: right, isMap: true})
			}
			// Port ranges print as "lo-hi".
			if anon != nil && anon.Spec.Interval && len(anon.Spec.Keys) == 1 && anon.Spec.Keys[0].Name == "inet_service" {
				if rng, ok := portRangeText(anon); ok {
					if x.Invert {
						emit(left + " != " + rng)
					} else {
						emit(left + " " + rng)
					}
					continue
				}
			}
			if x.HasDReg {
				continue
			}
			if anon != nil && anon.Spec.IsVerdictMap() {
				emit(left + " vmap " + right)
				continue
			}
			if x.Invert {
				emit(left + " != " + right)
			} else {
				emit(left + " " + right)
			}
		case Dynset:
			elem, ok := keyText(x.SReg)
			if !ok {
				return "", false
			}
			emit(fmt.Sprintf("%s @%s { %s }", x.Op, x.Set, elem))
		case Immediate:
			put(x.DReg, textVal{raw: x.Data, typ: dataTypes["integer"]})
		case VerdictExpr:
			emit(verdictText(&x.Verdict))
		case Nat:
			s, ok := natText(x, get, r.Family)
			if !ok {
				return "", false
			}
			emit(s)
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
			s := "masquerade"
			if len(flags) > 0 {
				s += " " + strings.Join(flags, ", ")
			}
			emit(s)
		case Reject:
			emit("reject")
		case Counter:
			emit("counter")
		case ObjRef:
			emit("counter name " + x.Name)
		default:
			return "", false
		}
	}
	return strings.Join(stmts, " "), true
}

func portRangeText(a *AnonSet) (string, bool) {
	// An interval inet_service set with one start/end pair is a range.
	if len(a.Elements) != 2 || !a.Elements[1].IntervalEnd {
		return "", false
	}
	lo := scalarText(dataTypes["inet_service"], a.Elements[0].Key)
	// end-exclusive -> inclusive hi = end - 1
	end := new(big.Int).SetBytes(a.Elements[1].Key)
	hi := new(big.Int).Sub(end, new(big.Int).SetInt64(1))
	hiB := hi.FillBytes(make([]byte, 2))
	hiS := scalarText(dataTypes["inet_service"], hiB)
	return lo + "-" + hiS, true
}

func mangleText(dest string, v textVal) (string, bool) {
	if v.hasBin {
		mask, xor := v.binMask, v.binXor
		var op string
		var val uint32
		switch {
		case mask == ^xor:
			op, val = "or", xor
		case mask == ^uint32(0):
			op, val = "xor", xor
		case xor == 0:
			op, val = "and", mask
		default:
			return "", false
		}
		// "mark set mark or 0x..." — the source is the other mark's load.
		// v.left carries it ("meta mark"/"ct mark"); dest is the store.
		src := v.left
		if src == "" {
			return "", false
		}
		return fmt.Sprintf("%s set %s %s %s", dest, src, op, hexOrDec(dataTypes["mark"], val)), true
	}
	if len(v.raw) == 4 {
		return fmt.Sprintf("%s set %s", dest, hexOrDec(dataTypes["mark"], binaryNativeUint32(v.raw))), true
	}
	return "", false
}

func natText(x Nat, get func(uint32) textVal, fam Family) (string, bool) {
	addr := get(x.RegAddr)
	// Map form: addr reg holds the lookup result with its key.
	if addr.isMap {
		famStr := string(x.Family)
		if famStr == "" {
			famStr = "ip"
		}
		return fmt.Sprintf("%s %s addr . port to %s map %s", x.Type, famStr, addr.mapKey, addr.mapRight), true
	}
	if len(addr.raw) == 0 {
		return "", false
	}
	typ := dataTypes["ipv4_addr"]
	if x.Family == FamilyIP6 {
		typ = dataTypes["ipv6_addr"]
	}
	addrStr := scalarText(typ, addr.raw)
	if x.RegProto != 0 {
		port := get(x.RegProto)
		if len(port.raw) == 0 {
			return "", false
		}
		portStr := scalarText(dataTypes["inet_service"], port.raw)
		if typ.Name == "ipv6_addr" {
			return fmt.Sprintf("%s to [%s]:%s", x.Type, addrStr, portStr), true
		}
		return fmt.Sprintf("%s to %s:%s", x.Type, addrStr, portStr), true
	}
	return fmt.Sprintf("%s to %s", x.Type, addrStr), true
}

// scalarText renders one encoded datatype value as nft's text does:
// addresses and protocol names as-is, ports/integers decimal, marks hex,
// interface names quoted.
func scalarText(dt DataType, b []byte) string {
	v := decodeValue(dt, b)
	switch dt.Name {
	case "ifname":
		return strconv.Quote(fmt.Sprint(v))
	case "mark":
		if n, ok := v.(int64); ok {
			return fmt.Sprintf("0x%x", uint32(n))
		}
		return fmt.Sprint(v)
	}
	switch x := v.(type) {
	case string:
		return x
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	default:
		return fmt.Sprint(x)
	}
}

// concatText renders a concatenated key/data: fields joined with " . ".
func concatText(types []DataType, b []byte) string {
	if len(types) == 1 {
		return scalarText(types[0], b)
	}
	var parts []string
	off := 0
	for _, t := range types {
		if off+t.Len > len(b) {
			break
		}
		parts = append(parts, scalarText(t, b[off:off+t.Len]))
		off += padLen(t.Len)
	}
	return strings.Join(parts, " . ")
}

func verdictText(v *Verdict) string {
	if v.Chain != "" {
		return v.Kind + " " + v.Chain
	}
	return v.Kind
}

// elementsText renders a set/map element list without the braces.
func elementsText(s *SetSpec, els []Element) string {
	if s.Interval {
		return intervalElementsText(s, els)
	}
	var parts []string
	for _, e := range els {
		k := concatText(s.Keys, e.Key)
		if e.Comment != "" {
			k += " comment " + strconv.Quote(e.Comment)
		}
		switch {
		case s.IsVerdictMap() && e.Verdict != nil:
			parts = append(parts, k+" : "+verdictText(e.Verdict))
		case s.IsMap():
			parts = append(parts, k+" : "+concatText(s.Data, e.Data))
		default:
			parts = append(parts, k)
		}
	}
	return strings.Join(parts, ", ")
}

func intervalElementsText(s *SetSpec, els []Element) string {
	var parts []string
	for i := 0; i < len(els); i++ {
		if els[i].IntervalEnd {
			continue
		}
		n := len(els[i].Key)
		lo := new(big.Int).SetBytes(els[i].Key)
		hi := new(big.Int).Sub(new(big.Int).Lsh(new(big.Int).SetInt64(1), uint(n*8)), new(big.Int).SetInt64(1))
		if i+1 < len(els) && els[i+1].IntervalEnd {
			hi = new(big.Int).Sub(new(big.Int).SetBytes(els[i+1].Key), new(big.Int).SetInt64(1))
		}
		parts = append(parts, rangeText(s.Keys[0], els[i].Key, lo, hi))
	}
	return strings.Join(parts, ", ")
}

func rangeText(t DataType, key []byte, lo, hi *big.Int) string {
	loB := lo.FillBytes(make([]byte, len(key)))
	hiB := hi.FillBytes(make([]byte, len(key)))
	if lo.Cmp(hi) == 0 {
		return scalarText(t, loB)
	}
	size := new(big.Int).Add(new(big.Int).Sub(hi, lo), new(big.Int).SetInt64(1))
	if (t.Name == "ipv4_addr" || t.Name == "ipv6_addr") && size.Sign() > 0 {
		if new(big.Int).And(size, new(big.Int).Sub(size, new(big.Int).SetInt64(1))).Sign() == 0 {
			host := size.BitLen() - 1
			if new(big.Int).Rsh(lo, uint(host)).Lsh(new(big.Int).Rsh(lo, uint(host)), uint(host)).Cmp(lo) == 0 {
				return scalarText(t, loB) + "/" + strconv.Itoa(len(key)*8-host)
			}
		}
	}
	return scalarText(t, loB) + "-" + scalarText(t, hiB)
}
