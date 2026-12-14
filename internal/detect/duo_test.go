package detect

import "testing"

// vpn.ncsu.edu's form, recorded 2026-12-14: its banner says to type "push" in the second
// password field, a Duo gateway. OSU, UIUC and Waterloo have the same field for Duo but say
// nothing about it.
func TestDuoBannerSuggestsDuoPush(t *testing.T) {
	d := ParseReply(fixture(t, "ncsu.xml"), "vpn.ncsu.edu", "")
	if got := d.Suggestion().MFA; got != "duo_push" {
		t.Fatalf("suggested mfa %q, want duo_push", got)
	}
}
