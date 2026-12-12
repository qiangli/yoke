package nftcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/coreutils/tool"
	"github.com/qiangli/yoke/pkg/nft"
)

// fake swaps the kernel for pkg/nft's in-memory backend (no root, no netlink).
func fake(t *testing.T) {
	t.Helper()
	b := nft.NewMemBackend()
	old := newBackend
	newBackend = func() (nft.Backend, error) { return b, nil }
	t.Cleanup(func() { newBackend = old })
}

func runNft(t *testing.T, stdin string, args ...string) (string, string, int) {
	t.Helper()
	var out, errb bytes.Buffer
	rc := &tool.RunContext{Ctx: context.Background(), Dir: t.TempDir(), FS: tool.NewLocalFS(),
		Stdio: tool.Stdio{Out: &out, Err: &errb, In: strings.NewReader(stdin)}}
	code := cmd.Run(rc, args)
	return out.String(), errb.String(), code
}

func TestVersionSatisfiesKnftables(t *testing.T) {
	out, _, code := runNft(t, "", "--version")
	// knftables.New rejects "nftables v0." and "nftables v1.0.0 ".
	if code != 0 || !strings.HasPrefix(out, "nftables v1.") || strings.HasPrefix(out, "nftables v1.0.0 ") {
		t.Fatalf("version = %q (%d)", out, code)
	}
}

func TestNetavarkJSONTransaction(t *testing.T) {
	fake(t)
	// Netavark's nftables Batch emits this schema for its inet table,
	// base chains, forwarding jump and subnet masquerade rule.
	tx := `{"nftables":[{"add":{"table":{"family":"inet","name":"netavark"}}},{"add":{"chain":{"family":"inet","table":"netavark","name":"FORWARD","type":"filter","hook":"forward","prio":0,"policy":"accept"}}},{"add":{"chain":{"family":"inet","table":"netavark","name":"POSTROUTING","type":"nat","hook":"postrouting","prio":100,"policy":"accept"}}},{"add":{"chain":{"family":"inet","table":"netavark","name":"nv_123_10_88_0_0_nm16"}}},{"add":{"rule":{"family":"inet","table":"netavark","chain":"POSTROUTING","expr":[{"match":{"left":{"payload":{"protocol":"ip","field":"saddr"}},"right":{"prefix":{"addr":"10.88.0.0","len":16}},"op":"=="}},{"jump":{"target":"nv_123_10_88_0_0_nm16"}}]}}},{"add":{"rule":{"family":"inet","table":"netavark","chain":"nv_123_10_88_0_0_nm16","expr":[{"match":{"left":{"payload":{"protocol":"ip","field":"daddr"}},"right":{"prefix":{"addr":"224.0.0.0","len":4}},"op":"!="}},{"masquerade":null}]}}}]}`
	if _, errb, code := runNft(t, tx, "-j", "-f", "-"); code != 0 {
		t.Fatalf("netavark transaction: %d %s", code, errb)
	}
	out, errb, code := runNft(t, "", "-j", "list", "table", "inet", "netavark")
	if code != 0 || !strings.Contains(out, `"name":"nv_123_10_88_0_0_nm16"`) || !strings.Contains(out, `"chain":"POSTROUTING"`) || !strings.Contains(out, `"masquerade":null`) {
		t.Fatalf("ruleset: %d %s %s", code, out, errb)
	}
}

func TestNetavarkEmptyJSONBatch(t *testing.T) {
	fake(t)
	if _, errb, code := runNft(t, `{"nftables":[]}`, "-j", "-f", "-"); code != 0 {
		t.Fatalf("empty netavark batch should succeed: %d %s", code, errb)
	}
}

func TestCapturedNetavarkJSONTransactions(t *testing.T) {
	b := nft.NewMemBackend()
	old := newBackend
	newBackend = func() (nft.Backend, error) { return b, nil }
	t.Cleanup(func() { newBackend = old })
	for _, name := range []string{"netavark-bridge.json", "netavark-portmap.json"} {
		input, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		if _, errb, code := runNft(t, string(input), "-j", "-f", "-"); code != 0 {
			t.Fatalf("%s: %d %s", name, code, errb)
		}
	}
	out, errb, code := runNft(t, "", "-j", "list", "table", "inet", "netavark")
	if code != 0 || !strings.Contains(out, `"name":"NETAVARK-HOSTPORT-DNAT"`) ||
		!strings.Contains(out, `"name":"nv_2f259bab_10_88_0_0_nm16_dnat"`) ||
		!strings.Contains(out, `"masquerade":null`) || !strings.Contains(out, `"dnat":{`) {
		t.Fatalf("captured netavark ruleset: %d %s %s", code, out, errb)
	}
	// Every rule in the inet netavark table that loads an IPv4 network-header
	// field must carry the implicit `meta nfproto ipv4` guard before it so
	// IPv6 packets cannot match IPv4 offsets.
	st, err := b.GetTable(nft.FamilyInet, "netavark")
	if err != nil {
		t.Fatal(err)
	}
	ipRules := 0
	for _, r := range st.Rules {
		hasNetPayload, guarded := false, false
		for i, e := range r.Exprs {
			if p, ok := e.(nft.Payload); ok && p.Base == nft.BaseNetwork {
				hasNetPayload = true
				if !guarded {
					t.Fatalf("chain %s rule %d has network payload without prior meta nfproto guard: %#v", r.Chain, r.Handle, r.Exprs)
				}
			}
			if m, ok := e.(nft.Meta); ok && m.Key == "nfproto" && !m.Set && i+1 < len(r.Exprs) {
				if c, ok := r.Exprs[i+1].(nft.Cmp); ok && c.Op == "eq" && c.Reg == m.DReg && bytes.Equal(c.Data, []byte{2}) {
					guarded = true
				}
			}
		}
		if hasNetPayload {
			ipRules++
		} else if guarded {
			t.Fatalf("chain %s rule %d emitted spurious meta nfproto without network payload: %#v", r.Chain, r.Handle, r.Exprs)
		}
	}
	if ipRules != 8 {
		t.Fatalf("guarded inet IPv4 payload rules = %d, want 8", ipRules)
	}
}

func TestNetavarkJSONForwardAndPortRules(t *testing.T) {
	fake(t)
	tx := `{"nftables":[{"add":{"table":{"family":"inet","name":"netavark"}}},{"add":{"chain":{"family":"inet","table":"netavark","name":"FORWARD","type":"filter","hook":"forward","prio":0,"policy":"accept"}}},{"add":{"chain":{"family":"inet","table":"netavark","name":"NETAVARK-HOSTPORT-SETMARK"}}},{"add":{"chain":{"family":"inet","table":"netavark","name":"NETAVARK-HOSTPORT-DNAT"}}},{"add":{"rule":{"family":"inet","table":"netavark","chain":"FORWARD","expr":[{"match":{"left":{"ct":{"key":"state"}},"right":"invalid","op":"in"}},{"drop":null}]}}},{"add":{"rule":{"family":"inet","table":"netavark","chain":"FORWARD","expr":[{"match":{"left":{"&":[{"ct":{"key":"mark"}},4096]},"right":4096,"op":"=="}},{"accept":null}]}}},{"add":{"rule":{"family":"inet","table":"netavark","chain":"NETAVARK-HOSTPORT-SETMARK","expr":[{"mangle":{"key":{"meta":{"key":"mark"}},"value":{"|":[{"meta":{"key":"mark"}},8192]}}}]}}},{"add":{"rule":{"family":"inet","table":"netavark","chain":"NETAVARK-HOSTPORT-DNAT","expr":[{"match":{"left":{"payload":{"protocol":"tcp","field":"dport"}},"right":8080,"op":"=="}},{"mangle":{"key":{"ct":{"key":"mark"}},"value":{"|":[{"meta":{"key":"mark"}},4096]}}},{"dnat":{"addr":"10.88.0.2","family":"ip","port":80}}]}}}]}`
	if _, errb, code := runNft(t, tx, "-j", "-f", "-"); code != 0 {
		t.Fatalf("netavark forward/port transaction: %d %s", code, errb)
	}
	out, errb, code := runNft(t, "", "-j", "list", "table", "inet", "netavark")
	if code != 0 || !strings.Contains(out, `"dnat":{"addr":"10.88.0.2"`) || !strings.Contains(out, `"drop":null`) {
		t.Fatalf("ruleset: %d %s %s", code, out, errb)
	}
	rangeRule := `{"nftables":[{"add":{"rule":{"family":"inet","table":"netavark","chain":"NETAVARK-HOSTPORT-DNAT","expr":[{"match":{"left":{"payload":{"protocol":"tcp","field":"dport"}},"right":{"range":[8080,8085]},"op":"=="}},{"accept":null}]}}}]}`
	if _, errb, code := runNft(t, rangeRule, "-j", "-f", "-"); code != 0 {
		t.Fatalf("port range: %d %s", code, errb)
	}
}

func TestNetavarkJSONSetMapAndTeardown(t *testing.T) {
	fake(t)
	tx := `{"nftables":[{"add":{"table":{"family":"inet","name":"netavark"}}},{"add":{"chain":{"family":"inet","table":"netavark","name":"FORWARD"}}},{"add":{"set":{"family":"inet","table":"netavark","name":"allowed","type":"ipv4_addr"}}},{"add":{"map":{"family":"inet","table":"netavark","name":"ports","type":"inet_service","map":"ipv4_addr"}}},{"add":{"element":{"family":"inet","table":"netavark","name":"allowed","elem":["10.88.0.2"]}}},{"add":{"element":{"family":"inet","table":"netavark","name":"ports","elem":[[8080,"10.88.0.2"]]}}},{"add":{"rule":{"family":"inet","table":"netavark","chain":"FORWARD","expr":[{"accept":null}]}}}]}`
	if _, errb, code := runNft(t, tx, "-j", "-f", "-"); code != 0 {
		t.Fatalf("add: %d %s", code, errb)
	}
	out, errb, code := runNft(t, "", "-j", "list", "table", "inet", "netavark")
	if code != 0 || !strings.Contains(out, `"name":"allowed"`) || !strings.Contains(out, `"name":"ports"`) {
		t.Fatalf("list: %d %s %s", code, out, errb)
	}
	var doc struct {
		Nftables []map[string]json.RawMessage `json:"nftables"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	var handle uint64
	for _, item := range doc.Nftables {
		if raw := item["rule"]; len(raw) > 0 {
			var r struct{ Handle uint64 }
			if err := json.Unmarshal(raw, &r); err != nil {
				t.Fatal(err)
			}
			handle = r.Handle
		}
	}
	if handle == 0 {
		t.Fatalf("no rule handle: %s", out)
	}
	del := fmt.Sprintf(`{"nftables":[{"delete":{"rule":{"family":"inet","table":"netavark","chain":"FORWARD","handle":%d,"expr":[{"accept":null}]}}},{"delete":{"table":{"family":"inet","name":"netavark"}}}]}`, handle)
	if _, errb, code := runNft(t, del, "-j", "-f", "-"); code != 0 {
		t.Fatalf("delete: %d %s", code, errb)
	}
	if _, _, code := runNft(t, "", "-j", "list", "table", "inet", "netavark"); code == 0 {
		t.Fatal("table still exists")
	}
}

func TestNetavarkJSONRejectsUnknownStatement(t *testing.T) {
	fake(t)
	tx := `{"nftables":[{"add":{"rule":{"family":"inet","table":"netavark","chain":"FORWARD","expr":[{"queue":null}]}}}]}`
	if _, errb, code := runNft(t, tx, "-j", "-f", "-"); code == 0 || !strings.Contains(errb, "unsupported JSON statement") {
		t.Fatalf("unexpected result: %d %s", code, errb)
	}
}

func TestNetavarkJSONInsertRuleFirst(t *testing.T) {
	fake(t)
	tx := `{"nftables":[{"add":{"table":{"family":"inet","name":"netavark"}}},{"add":{"chain":{"family":"inet","table":"netavark","name":"INPUT"}}},{"add":{"rule":{"family":"inet","table":"netavark","chain":"INPUT","expr":[{"drop":null}]}}},{"insert":{"rule":{"family":"inet","table":"netavark","chain":"INPUT","expr":[{"accept":null}]}}}]}`
	if _, errb, code := runNft(t, tx, "-j", "-f", "-"); code != 0 {
		t.Fatalf("insert: %d %s", code, errb)
	}
	out, errb, code := runNft(t, "", "-j", "list", "chain", "inet", "netavark", "INPUT")
	if code != 0 {
		t.Fatalf("list: %d %s", code, errb)
	}
	if strings.Index(out, `"accept":null`) > strings.Index(out, `"drop":null`) {
		t.Fatalf("insert did not prepend: %s", out)
	}
}

func TestNetavarkJSONBridgeSourceShapes(t *testing.T) {
	fake(t)
	tx := `{"nftables":[{"add":{"table":{"family":"inet","name":"netavark"}}},{"add":{"chain":{"family":"inet","table":"netavark","name":"INPUT","type":"filter","hook":"input","prio":0,"policy":"accept"}}},{"add":{"chain":{"family":"inet","table":"netavark","name":"PREROUTING","type":"nat","hook":"prerouting","prio":-100,"policy":"accept"}}},{"add":{"chain":{"family":"inet","table":"netavark","name":"NETAVARK-HOSTPORT-DNAT"}}},{"add":{"chain":{"family":"inet","table":"netavark","name":"nv_123_10_88_0_0_nm16"}}},{"add":{"rule":{"family":"inet","table":"netavark","chain":"PREROUTING","expr":[{"match":{"left":{"fib":{"result":"type","flags":["daddr"]}},"right":"local","op":"=="}},{"jump":{"target":"NETAVARK-HOSTPORT-DNAT"}}]}}},{"add":{"rule":{"family":"inet","table":"netavark","chain":"INPUT","expr":[{"match":{"left":{"payload":{"protocol":"ip","field":"saddr"}},"right":{"prefix":{"addr":"10.88.0.0","len":16}},"op":"=="}},{"match":{"left":{"meta":{"key":"l4proto"}},"right":{"set":["udp","tcp"]},"op":"=="}},{"match":{"left":{"payload":{"protocol":"th","field":"dport"}},"right":53,"op":"=="}},{"accept":null}]}}},{"add":{"rule":{"family":"inet","table":"netavark","chain":"nv_123_10_88_0_0_nm16","expr":[{"match":{"left":{"payload":{"protocol":"ip","field":"daddr"}},"right":{"prefix":{"addr":"224.0.0.0","len":4}},"op":"!="}},{"snat":{"addr":"192.0.2.10","family":"ip"}}]}}}]}`
	if _, errb, code := runNft(t, tx, "-j", "-f", "-"); code != 0 {
		t.Fatalf("bridge shapes: %d %s", code, errb)
	}
	out, errb, code := runNft(t, "", "-j", "list", "table", "inet", "netavark")
	if code != 0 || !strings.Contains(out, `"fib":{"flags":["daddr"],"result":"type"}`) || !strings.Contains(out, `"snat":{"addr":"192.0.2.10"`) {
		t.Fatalf("ruleset: %d %s %s", code, out, errb)
	}
}

func TestKnftablesContract(t *testing.T) {
	fake(t)
	// knftables.New's probe, then a transaction, both over stdin.
	if _, errb, code := runNft(t, "add table ip kube-proxy { comment \"test\" ; }\n", "--check", "-f", "-"); code != 0 {
		t.Fatalf("check probe: %d %s", code, errb)
	}
	tx := `add table ip kube-proxy { comment "rules for kube-proxy" ; }
add chain ip kube-proxy services
add map ip kube-proxy service-ips { type ipv4_addr . inet_proto . inet_service : verdict ; comment "ClusterIP, ExternalIP and LoadBalancer IP traffic" ; }
add rule ip kube-proxy services ip daddr . meta l4proto . th dport vmap @service-ips
add element ip kube-proxy service-ips { 10.43.0.10 . udp . 53 : goto services }
`
	if _, errb, code := runNft(t, tx, "-f", "-"); code != 0 {
		t.Fatalf("-f -: %d %s", code, errb)
	}

	out, errb, code := runNft(t, "", "--json", "list", "map", "ip", "kube-proxy", "service-ips")
	if code != 0 {
		t.Fatalf("list map: %d %s", code, errb)
	}
	var v struct {
		Nftables []map[string]json.RawMessage `json:"nftables"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil || len(v.Nftables) != 2 {
		t.Fatalf("list map output %q: %v", out, err)
	}
	if !strings.Contains(string(v.Nftables[1]["map"]), `"elem":[[{"concat":["10.43.0.10","udp",53]},{"goto":{"target":"services"}}]]`) {
		t.Fatalf("map = %s", v.Nftables[1]["map"])
	}

	if out, _, code = runNft(t, "", "--json", "--terse", "list", "table", "ip", "kube-proxy"); code != 0 || !strings.Contains(out, `"chain":{`) || strings.Contains(out, `"elem"`) {
		t.Fatalf("terse list table: %d %q", code, out)
	}
	if out, _, code = runNft(t, "", "-j", "list", "counters", "table", "ip", "kube-proxy"); code != 0 || !strings.Contains(out, `"metainfo"`) {
		t.Fatalf("list counters: %d %q", code, out)
	}

	// Not-found: non-zero exit, and the phrase knftables.IsNotFound looks
	// for on the FIRST stderr line.
	_, errb, code = runNft(t, "", "--json", "list", "set", "ip", "kube-proxy", "absent")
	if code != 1 || !strings.Contains(strings.SplitN(errb, "\n", 2)[0], "No such file or directory") {
		t.Fatalf("absent set: %d %q", code, errb)
	}
	_, errb, code = runNft(t, "delete table ip nope\n", "-f", "-")
	if code != 1 || !strings.Contains(strings.SplitN(errb, "\n", 2)[0], "No such file or directory") {
		t.Fatalf("delete absent table: %d %q", code, errb)
	}

	// Operand form, same language.
	if _, errb, code = runNft(t, "", "add", "chain", "ip", "kube-proxy", "extra"); code != 0 {
		t.Fatalf("operand form: %d %s", code, errb)
	}
}

// nft(8) -a/--handle: "Show object handles in output." In JSON output
// (libnftables-json(5)) every table, chain and rule carries "handle":
// NUMBER — the same values text mode prints as "# handle N". The
// in-memory backend assigns handles in creation order, so the expected
// handles below are built by hand from that documented format.
func TestListWithObjectHandles(t *testing.T) {
	fake(t)
	tx := "add table ip t\nadd chain ip t c\nadd rule ip t c accept\n"
	if _, errb, code := runNft(t, tx, "-f", "-"); code != 0 {
		t.Fatalf("setup: %d %s", code, errb)
	}
	for _, flag := range []string{"-a", "--handle"} {
		t.Run(flag, func(t *testing.T) {
			out, errb, code := runNft(t, "", "-j", flag, "list", "table", "ip", "t")
			if code != 0 {
				t.Fatalf("list %s: %d %s", flag, code, errb)
			}
			var doc struct {
				Nftables []map[string]json.RawMessage `json:"nftables"`
			}
			if err := json.Unmarshal([]byte(out), &doc); err != nil {
				t.Fatalf("%s: bad JSON: %v", flag, err)
			}
			handles := map[string]uint64{}
			for _, item := range doc.Nftables {
				for _, kind := range []string{"table", "chain", "rule"} {
					if raw, ok := item[kind]; ok {
						var o struct{ Handle uint64 }
						if err := json.Unmarshal(raw, &o); err != nil {
							t.Fatal(err)
						}
						handles[kind] = o.Handle
					}
				}
			}
			if handles["table"] != 1 || handles["chain"] != 2 || handles["rule"] != 3 {
				t.Fatalf("%s: handles = %v, want table 1 chain 2 rule 3: %s", flag, handles, out)
			}
		})
	}
}

func TestUnsupportedFailsLoudly(t *testing.T) {
	fake(t)
	for _, args := range [][]string{
		{"-f", "-", "extra"}, // stray operand
		{},                   // no command
	} {
		if _, errb, code := runNft(t, "", args...); code == 0 || errb == "" {
			t.Errorf("%q: want failure with a diagnostic, got %d", args, code)
		}
	}
	if _, errb, code := runNft(t, "add rule ip t c log\n", "-f", "-"); code != 1 || !strings.HasPrefix(errb, "Error: ") {
		t.Errorf("unsupported statement: %d %q", code, errb)
	}
}

// The default text form of `list` (what agents read first) renders
// table/chain/ruleset in nft(8)'s documented shape (one TAB per indent
// level, blank line between objects), with `-a` adding the "# handle N"
// markers. See TestListTextMatchesNftDocs for the exact block; this checks
// the CLI plumbing for the documented invocations.
func TestListTextCommand(t *testing.T) {
	fake(t)
	tx := "add table ip t\nadd chain ip t c { type filter hook input priority 0 ; }\nadd rule ip t c accept\n"
	if _, errb, code := runNft(t, tx, "-f", "-"); code != 0 {
		t.Fatalf("setup: %d %s", code, errb)
	}
	// Byte-exact: the same shape as `nft list table` in nftables v1.0.9.
	wantTable := "table ip t {\n" +
		"\tchain c {\n" +
		"\t\ttype filter hook input priority filter; policy accept;\n" +
		"\t\taccept\n" +
		"\t}\n" +
		"}\n"
	out, errb, code := runNft(t, "", "list", "table", "ip", "t")
	if code != 0 || out != wantTable {
		t.Errorf("list table: %d %s got=%q want=%q", code, errb, out, wantTable)
	}
	for _, args := range [][]string{
		{"list", "ruleset"},
		{"list", "table", "ip", "t"},
		{"list", "chain", "ip", "t", "c"},
	} {
		out, errb, code := runNft(t, "", args...)
		if code != 0 || !strings.Contains(out, "table ip t {") || !strings.Contains(out, "\tchain c {") ||
			!strings.Contains(out, "\t\ttype filter hook input priority filter; policy accept;") ||
			!strings.Contains(out, "\t\taccept") {
			t.Errorf("%q: %d %s %s", args, code, out, errb)
		}
	}
	out, errb, code = runNft(t, "", "-a", "list", "table", "ip", "t")
	if code != 0 || !strings.Contains(out, "{ # handle 1") || !strings.Contains(out, "\t\taccept # handle 3") {
		t.Errorf("-a: %d %s %s", code, out, errb)
	}
	// JSON listings still work, including ruleset.
	out, errb, code = runNft(t, "", "-j", "list", "ruleset")
	if code != 0 || !strings.Contains(out, `"name":"t"`) {
		t.Errorf("-j ruleset: %d %s %s", code, out, errb)
	}
}

// The kernel can contain rules created by nft or by an older helper. Discard
// the input JSON so the replay has to find rules from their compiled statements.
type backendWithoutRuleJSON struct{ nft.Backend }

func (b backendWithoutRuleJSON) AddRule(r *nft.RuleSpec) {
	rule := *r
	rule.JSONExpr = nil
	b.Backend.AddRule(&rule)
}

func (b backendWithoutRuleJSON) InsertRule(r *nft.RuleSpec) {
	rule := *r
	rule.JSONExpr = nil
	b.Backend.InsertRule(&rule)
}

func TestNetavarkFindsExistingBaseRules(t *testing.T) {
	fake(t)
	memory := newBackend
	newBackend = func() (nft.Backend, error) {
		b, err := memory()
		return backendWithoutRuleJSON{b}, err
	}
	// Model the driver predicates for the base rules in the bridge capture.
	// They inspect listed statements in the selected chain, checking a
	// statement kind, jump target, or match RHS rather than comparing rules.
	type baseRule struct {
		chain, statement string
		field            string
		value            any
	}
	base := []baseRule{
		{"POSTROUTING", "match", "right", float64(8192)},
		{"NETAVARK-HOSTPORT-SETMARK", "mangle", "", nil},
		{"PREROUTING", "jump", "target", "NETAVARK-HOSTPORT-DNAT"},
		{"OUTPUT", "jump", "target", "NETAVARK-HOSTPORT-DNAT"},
		{"FORWARD", "drop", "", nil},
		{"FORWARD", "match", "right", float64(4096)},
		{"FORWARD", "jump", "target", "NETAVARK-ISOLATION-1"},
		{"NETAVARK-ISOLATION-1", "match", "right", "podman0"},
		{"NETAVARK-ISOLATION-2", "match", "right", "podman0"},
		{"NETAVARK-ISOLATION-3", "jump", "target", "NETAVARK-ISOLATION-2"},
	}
	type rule struct {
		Chain string
		Expr  []map[string]any
	}
	type object struct {
		Rule  *rule
		Chain *struct{ Name string }
	}
	matches := func(r *rule, spec baseRule) bool {
		if r == nil || r.Chain != spec.chain {
			return false
		}
		for _, stmt := range r.Expr {
			body, ok := stmt[spec.statement]
			if ok && spec.field == "" {
				return true
			}
			if fields, ok := body.(map[string]any); ok && fields[spec.field] == spec.value {
				return true
			}
		}
		return false
	}
	read := func() []object {
		t.Helper()
		out, stderr, code := runNft(t, "", "-j", "list", "table", "inet", "netavark")
		if code != 0 {
			t.Fatalf("list: %d %s", code, stderr)
		}
		var doc struct{ Nftables []object }
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatal(err)
		}
		return doc.Nftables
	}
	count := func(objects []object, spec baseRule) int {
		n := 0
		for _, o := range objects {
			if matches(o.Rule, spec) {
				n++
			}
		}
		return n
	}

	var bridgeRuleCount int
	for pass := 1; pass <= 2; pass++ {
		for _, name := range []string{"netavark-bridge.json", "netavark-portmap.json"} {
			input, err := os.ReadFile(filepath.Join("testdata", name))
			if err != nil {
				t.Fatal(err)
			}
			if pass == 2 {
				existing := read()
				chains := map[string]bool{}
				for _, o := range existing {
					if o.Chain != nil {
						chains[o.Chain.Name] = true
					}
				}
				var batch struct {
					Nftables []json.RawMessage `json:"nftables"`
				}
				if err := json.Unmarshal(input, &batch); err != nil {
					t.Fatal(err)
				}
				pending := batch.Nftables[:0]
				for _, raw := range batch.Nftables {
					var cmd struct{ Add, Insert object }
					if err := json.Unmarshal(raw, &cmd); err != nil {
						t.Fatal(err)
					}
					o := cmd.Add
					if cmd.Insert.Rule != nil {
						o = cmd.Insert
					}
					if o.Chain != nil && chains[o.Chain.Name] {
						continue
					}
					if o.Rule != nil && name == "netavark-bridge.json" {
						keep := !chains["nv_2f259bab_10_88_0_0_nm16"]
						for _, spec := range base {
							if matches(o.Rule, spec) {
								keep = count(existing, spec) == 0
								break
							}
						}
						// The remaining bridge rules are installed only when
						// the driver creates the subnet chain.
						if !keep {
							continue
						}
					}
					// The port driver emits per-port rules for each publication.
					pending = append(pending, raw)
				}
				batch.Nftables = pending
				input, err = json.Marshal(batch)
				if err != nil {
					t.Fatal(err)
				}
			}
			if _, stderr, code := runNft(t, string(input), "-j", "-f", "-"); code != 0 {
				t.Fatalf("pass %d %s: %d %s", pass, name, code, stderr)
			}
			if name == "netavark-bridge.json" {
				b, err := memory()
				if err != nil {
					t.Fatal(err)
				}
				state, err := b.GetTable(nft.FamilyInet, "netavark")
				if err != nil {
					t.Fatal(err)
				}
				if pass == 1 {
					bridgeRuleCount = len(state.Rules)
				} else if got, want := len(state.Rules), bridgeRuleCount+4; got != want {
					t.Errorf("bridge replay changed the rule count: got %d, want %d including first port publication", got, want)
				}
			}
		}
	}
	listed := read()
	for _, spec := range base {
		if n := count(listed, spec); n != 1 {
			t.Errorf("%+v: got %d matching rules after two passes, want 1", spec, n)
		}
	}
}
