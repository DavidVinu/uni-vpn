package universities

import (
	"testing"
	"time"
)

// a retiring id that the registry no longer has (TAMU's entry removed in a later release,
// its retiring row left) matches the registry's first profile.
func TestRetiringIDNotInTheRegistry(t *testing.T) {
	retiring["gone-uni"] = retirement{"2026-01-01", time.UTC}
	defer delete(retiring, "gone-uni")
	first := Registry()[0]
	if GatewayRetired(first.Host, time.Now()) {
		t.Fatalf("%s (%s) reported as switched off", first.ID, first.Host)
	}
}
