package unifi

import (
	"slices"
	"strings"

	"github.com/StealthCat/FlowWatch/integrations/identity"
)

// Enriched is the answer of the lease and PTR sources, and beside it what the controller calls
// the client. Labels are untrusted text with their own times. They are not part of Identity,
// because its readers take every name there for the name of the device.
type Enriched struct {
	identity.Identity
	Labels []Name
}

// Enrich puts the inventory beside id, which is not changed. A label proves nothing: it does
// not give, confirm, contradict or settle a name, and no confidence moves. Only two things can
// add a conflict: competing holders, and a known hostname that differs from one of the same time.
func Enrich(id identity.Identity, a Answer) Enriched {
	out := Enriched{Identity: id}
	if id.State == identity.Disabled || a.State == Disabled {
		return out // either gate is shut
	}
	out.Names = slices.Clone(id.Names)
	conflict := a.Holders > 1
	for _, n := range a.Names {
		var alike, agrees bool
		for _, x := range id.Names {
			if !x.From.After(n.To) && !n.From.After(x.To) {
				alike, agrees = true, agrees || same(x.Name, n.Name)
			}
		}
		if n.Kind != Hostname || len(id.Names) > 0 && !alike {
			out.Labels = append(out.Labels, n) // nothing to compare it with
			continue
		}
		conflict = conflict || alike && !agrees
		c := identity.Low
		if n.Confidence == "medium" {
			c = identity.Medium // never high, whatever the inventory says
		}
		out.Names = append(out.Names, identity.Name{Name: n.Name, Evidence: "inventory", Confidence: c, From: n.From, To: n.To})
	}
	if conflict {
		out.State = identity.Conflict
		for i := range out.Names {
			if out.Names[i].Confidence == identity.High {
				out.Names[i].Confidence = identity.Medium // as between a lease and a PTR name
			}
		}
	} else if out.State != identity.Conflict && len(out.Names) > 0 {
		out.State = identity.Resolved
	}
	if out.Names = out.Names[:min(len(out.Names), maxNames)]; out.Names == nil {
		out.Names = []identity.Name{}
	}
	return out
}

// same is the rule between a lease and a PTR name: "nas" and "nas.example" agree.
func same(a, b string) bool {
	a, b = strings.ToLower(a), strings.ToLower(b)
	return a == b || strings.HasPrefix(a, b+".") || strings.HasPrefix(b, a+".")
}
