package ask

import "fmt"

// CheckCircleLease requires a matching host rule in addition to the
// digest-bound owner decision. A missing file confers no sharing authority.
func CheckCircleLease(circle, member, binding string) error {
	rules, _, err := LoadRules("")
	if err != nil {
		return err
	}
	if rules == nil {
		return fmt.Errorf("no host approval rule for circle leases")
	}
	n := &Need{Kind: NeedApproval, Labels: []string{"pool-lease", "circle:" + circle, "member:" + member, "binding:" + binding}}
	v := rules.evaluate(Request{Approval: &Approval{Source: SourceGatewayMember, Need: n}})
	if !v.allowed {
		return fmt.Errorf("host approval rule refused lease: %s", v.cause)
	}
	return nil
}
