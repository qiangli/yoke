package nft

import (
	"strings"
	"testing"
)

// Text-mode `list` output follows nft(8)'s documented format (see
// Output_text_modifiers in the nftables docs): "table FAM NAME {",
// one TAB per indent level and a blank line between consecutive objects
// inside a table, "type filter hook input priority filter; policy accept;",
// "type inet_service" / "elements = { ... }", and "-a" adding " # handle N".
func TestListTextMatchesNftDocs(t *testing.T) {
	b := NewMemBackend()
	mustRun(t, b, `add table inet mytable
add chain inet mytable mychain { type filter hook input priority 0 ; }
add chain inet mytable regular
add rule inet mytable mychain tcp dport 22 accept comment "ssh"
add set inet mytable servers { type ipv4_addr ; }
add element inet mytable servers { 192.0.2.10 }
add map inet mytable services { type inet_proto . inet_service : verdict ; }
add element inet mytable services { tcp . 22 : jump regular }
`)
	out, err := ListText(b, ListArgs{What: "table", Family: FamilyInet, Table: "mytable"})
	if err != nil {
		t.Fatal(err)
	}
	want := "table inet mytable {\n" +
		"\tset servers {\n" +
		"\t\ttype ipv4_addr\n" +
		"\t\telements = { 192.0.2.10 }\n" +
		"\t}\n" +
		"\n" +
		"\tmap services {\n" +
		"\t\ttype inet_proto . inet_service : verdict\n" +
		"\t\telements = { tcp . 22 : jump regular }\n" +
		"\t}\n" +
		"\n" +
		"\tchain mychain {\n" +
		"\t\ttype filter hook input priority filter; policy accept;\n" +
		"\t\ttcp dport 22 accept comment \"ssh\"\n" +
		"\t}\n" +
		"\n" +
		"\tchain regular {\n" +
		"\t}\n" +
		"}\n"
	if string(out) != want {
		t.Errorf("got:\n%s\nwant:\n%s", out, want)
	}
	// -a appends " # handle N" after every opening brace and rule.
	withHandles, err := ListText(b, ListArgs{What: "table", Family: FamilyInet, Table: "mytable", Handle: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		"table inet mytable { # handle 1\n",
		"\tset servers { # handle 5\n",
		"\tmap services { # handle 6\n",
		"\tchain mychain { # handle 2\n",
		"\t\ttcp dport 22 accept comment \"ssh\" # handle 4\n",
	} {
		if !strings.Contains(string(withHandles), s) {
			t.Errorf("missing %q in:\n%s", s, withHandles)
		}
	}
}

func TestListTextChainSetMap(t *testing.T) {
	b := NewMemBackend()
	mustRun(t, b, `add table inet mytable
add chain inet mytable mychain { type filter hook input priority 0 ; }
add rule inet mytable mychain tcp dport 22 accept
add set inet mytable servers { type ipv4_addr ; }
add element inet mytable servers { 192.0.2.10 }
add map inet mytable services { type inet_proto . inet_service : verdict ; }
`)
	got, err := ListText(b, ListArgs{What: "chain", Family: FamilyInet, Table: "mytable", Name: "mychain"})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "table inet mytable {\n\tchain mychain {\n\t\ttype filter hook input priority filter; policy accept;\n\t\ttcp dport 22 accept\n\t}\n}\n" {
		t.Errorf("chain:\n%s", got)
	}
	got, err = ListText(b, ListArgs{What: "set", Family: FamilyInet, Table: "mytable", Name: "servers"})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "table inet mytable {\n\tset servers {\n\t\ttype ipv4_addr\n\t\telements = { 192.0.2.10 }\n\t}\n}\n" {
		t.Errorf("set:\n%s", got)
	}
	terse, err := ListText(b, ListArgs{What: "set", Family: FamilyInet, Table: "mytable", Name: "servers", Terse: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(terse), "elements") || !strings.Contains(string(terse), "type ipv4_addr") {
		t.Errorf("terse set:\n%s", terse)
	}
	if _, err := ListText(b, ListArgs{What: "set", Family: FamilyInet, Table: "mytable", Name: "services"}); err == nil {
		t.Error("set was named a map; want not-found")
	}
	// Missing objects fail loudly, as in nft.
	if _, err := ListText(b, ListArgs{What: "chain", Family: FamilyInet, Table: "mytable", Name: "absent"}); err == nil {
		t.Error("absent chain: want error")
	}
}

func TestListTextRuleset(t *testing.T) {
	b := NewMemBackend()
	mustRun(t, b, "add table ip a\nadd chain ip a c\n")
	mustRun(t, b, "add table inet z\n")
	out, err := ListText(b, ListArgs{What: "ruleset"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(out), "table ip a {\n") || !strings.Contains(string(out), "}\n\ntable inet z {") || !strings.HasSuffix(string(out), "}\n") {
		t.Errorf("ruleset:\n%s", out)
	}
	// Family filter, as in `nft list ruleset ip`.
	filtered, err := ListText(b, ListArgs{What: "ruleset", Family: FamilyInet})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(filtered), "table ip") || !strings.Contains(string(filtered), "table inet z") {
		t.Errorf("filtered ruleset:\n%s", filtered)
	}
	// Empty ruleset prints nothing, as real nft does.
	empty, err := ListText(NewMemBackend(), ListArgs{What: "ruleset"})
	if err != nil || len(empty) != 0 {
		t.Errorf("empty = %q, %v; want empty", empty, err)
	}
	// JSON ruleset carries the same tables.
	jout, err := ListJSON(b, ListArgs{What: "ruleset"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(jout), `"name":"a"`) || !strings.Contains(string(jout), `"name":"z"`) {
		t.Errorf("JSON ruleset: %s", jout)
	}
}

func TestListTextRuleShapes(t *testing.T) {
	b := NewMemBackend()
	mustRun(t, b, "add table ip t\nadd chain ip t c\nadd chain ip t a\nadd rule ip t c ct state established,related accept\n")
	mustRun(t, b, "add table inet nat\nadd chain inet nat POSTROUTING { type nat hook postrouting priority 100 ; }\nadd rule inet nat POSTROUTING ip saddr 10.88.0.0/16 ip daddr != 224.0.0.0/4 masquerade\n")
	text := func() string {
		t.Helper()
		out, err := ListText(b, ListArgs{What: "ruleset"})
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	for _, s := range []string{
		"ct state established,related accept",
		"type nat hook postrouting priority srcnat; policy accept;",
		"ip saddr 10.88.0.0/16 ip daddr != 224.0.0.0/4 masquerade",
	} {
		if !strings.Contains(text(), s) {
			t.Errorf("missing %q in:\n%s", s, text())
		}
	}
}

// The byte-exact output of nftables v1.0.9 `nft list table inet
// qa_probe` (verified with `cat -A`): one TAB per indent level, one
// blank line between consecutive objects inside the table.
func TestListTextQaProbeByteExact(t *testing.T) {
	b := NewMemBackend()
	mustRun(t, b, `add table inet qa_probe
add set inet qa_probe s { type ipv4_addr ; }
add element inet qa_probe s { 192.0.2.10 }
add chain inet qa_probe c { type filter hook input priority 0 ; }
`)
	out, err := ListText(b, ListArgs{What: "table", Family: FamilyInet, Table: "qa_probe"})
	if err != nil {
		t.Fatal(err)
	}
	want := "table inet qa_probe {\n" +
		"\tset s {\n" +
		"\t\ttype ipv4_addr\n" +
		"\t\telements = { 192.0.2.10 }\n" +
		"\t}\n" +
		"\n" +
		"\tchain c {\n" +
		"\t\ttype filter hook input priority filter; policy accept;\n" +
		"\t}\n" +
		"}\n"
	if string(out) != want {
		t.Errorf("got:\n%q\nwant:\n%q", out, want)
	}
}
