package universities

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/DavidVinu/uni-vpn/internal/i18n"
)

func ids(profiles []Profile) []string {
	out := []string{}
	for _, p := range profiles {
		out = append(out, p.ID)
	}
	return out
}

func mustGet(t *testing.T, id string) Profile {
	t.Helper()
	p, ok := Get(id)
	if !ok {
		t.Fatalf("no profile %q", id)
	}
	return p
}

func TestShippedRegistryLoads(t *testing.T) {
	want := []string{
		"heidelberg", "ethz", "ethz-students", "bremen", "muenster", "marburg", "marburg-students", "stanford",
		"harvard-fasrc", "stuttgart", "stuttgart-students",
		"bonn", "mannheim", "kassel", "kassel-students", "fu-berlin", "oxford", "tamu", "ucf", "osu", "utexas",
		"asu", "ufl", "umn", "uiuc", "uga", "unc", "ncsu", "ncsu-students", "uwaterloo", "uottawa",
		"uottawa-students", "carleton", "hku", "hku-students", "ugr", "uni-halle",
		"hs-flensburg", "w-hs", "hs-offenburg", "uni-hamburg", "uni-jena", "uni-weimar", "th-koeln", "thu", "uni-ulm",
		"tu-braunschweig"}
	got := ids(Registry())
	sort.Strings(got)
	sort.Strings(want)
	if !slices.Equal(got, want) {
		t.Fatalf("registry ids = %v", got)
	}
}

func TestHeidelbergKeepsTodaysValues(t *testing.T) {
	hd := mustGet(t, "heidelberg")
	if hd.Host != "vpn-ac.uni-heidelberg.de" || hd.Useragent != "AnyConnect Linux_64 5.1.18.314" || hd.MFA != "totp_field" {
		t.Fatalf("heidelberg = %+v", hd)
	}
	if hd.NoExternalAuth {
		t.Error("today's command line has no --no-external-auth")
	}
	if hd.Usergroup != "" || hd.Authgroup != "" || hd.UsernameSuffix != "" || hd.OS != "" {
		t.Errorf("groups/suffix/os not empty: %+v", hd)
	}
	if hd.MFAPortalURL != "https://mfa.uni-heidelberg.de/" {
		t.Errorf("portal = %q", hd.MFAPortalURL)
	}
	want := []string{"sogo.uni-heidelberg.de", "elearning-med.uni-heidelberg.de", "cip.dmed.uni-heidelberg.de",
		"heico.uni-heidelberg.de", "moodle.uni-heidelberg.de", "yoki.urz.uni-heidelberg.de", "m365.urz.uni-heidelberg.de",
		"lsf.uni-heidelberg.de", "telefonbuch.uni-heidelberg.de", "heibot-it.urz.uni-heidelberg.de",
		"doktoranden.uni-heidelberg.de", "myprint.uni-heidelberg.de"}
	if !slices.Equal(hd.DefaultDomains, want) {
		t.Errorf("default_domains = %v", hd.DefaultDomains)
	}
	if !strings.Contains(hd.MFASteps[0], "{portal}") {
		t.Errorf("mfa_steps[0] = %q", hd.MFASteps[0])
	}
}

// The guide needs a step that takes the QR code and one that shows the code to test, and a
// picture for every step.
func TestHeidelbergGuideIsComplete(t *testing.T) {
	hd := mustGet(t, "heidelberg")
	joined := strings.Join(hd.MFASteps, "\n")
	for _, marker := range []string{"{portal}", "{shot}", "{secret}", "{code}", "Abschließen"} {
		if !strings.Contains(joined, marker) {
			t.Errorf("no %s in %q", marker, hd.MFASteps)
		}
	}
	if len(hd.MFAPictures) != len(hd.MFASteps) {
		t.Fatal(hd.MFAPictures)
	}
	if public := hd.Public(); !slices.Equal(public.MFAPictures, hd.MFAPictures) {
		t.Fatal(public.MFAPictures)
	}
}

func TestOnlyHeidelbergIsVerified(t *testing.T) {
	var verified []string
	for _, p := range Registry() {
		if p.Verified {
			verified = append(verified, p.ID)
		}
	}
	if !slices.Equal(verified, []string{"heidelberg"}) {
		t.Fatalf("verified = %v", verified)
	}
}

func TestSAMLUniversitiesAreMarked(t *testing.T) {
	var saml []string
	for _, p := range Registry() {
		if p.MFA == "saml" {
			saml = append(saml, p.ID)
		}
	}
	sort.Strings(saml)
	want := []string{"asu", "carleton", "fu-berlin", "hs-offenburg", "kassel", "kassel-students", "oxford", "th-koeln", "ucf", "uga", "unc", "uni-hamburg", "utexas"}
	if !slices.Equal(saml, want) {
		t.Fatalf("saml = %v", saml)
	}
}

func TestProfilesFromTheProbes(t *testing.T) {
	tests := []struct{ id, field, got, want string }{
		{"marburg", "authgroup", mustGet(t, "marburg").Authgroup, "unimr-vpn-staff-Passwort+2FA"},
		{"marburg", "mfa", mustGet(t, "marburg").MFA, "totp_append"},
		{"stanford", "authgroup", mustGet(t, "stanford").Authgroup, "Stanford-Full"},
		{"stanford", "mfa", mustGet(t, "stanford").MFA, "duo_push"},
		{"ethz", "username_suffix", mustGet(t, "ethz").UsernameSuffix, "@staff-net.ethz.ch"},
		{"kassel", "os", mustGet(t, "kassel").OS, "win"},
		{"umn", "host", mustGet(t, "umn").Host, "tc-vpn-1.vpn.umn.edu"},
		// The full tunnel: library publishers see a university address only through it.
		{"umn", "authgroup", mustGet(t, "umn").Authgroup, "AnyConnect-UofMvpnFull"},
		{"uiuc", "authgroup", mustGet(t, "uiuc").Authgroup, "OpenConnect2 (All)"},
		{"ugr", "mfa", mustGet(t, "ugr").MFA, "totp_field"},
		// Gateways that list several groups: without one openconnect asks, and sign-in fails.
		{"bremen", "authgroup", mustGet(t, "bremen").Authgroup, "Tunnel-All-Traffic"},
		{"mannheim", "authgroup", mustGet(t, "mannheim").Authgroup, "WebVPN"},
		{"ncsu", "authgroup", mustGet(t, "ncsu").Authgroup, "1-Faculty-and-Staff"},
		{"uni-halle", "authgroup", mustGet(t, "uni-halle").Authgroup, "VPN"},
		{"w-hs", "authgroup", mustGet(t, "w-hs").Authgroup, "VPN+MFA"},
		{"hku", "mfa", mustGet(t, "hku").MFA, "totp_field"},
		{"hku", "username_suffix", mustGet(t, "hku").UsernameSuffix, "@hku.hk"},
		// Students sign in with their own group, user name ending or second factor.
		{"ethz-students", "authgroup", mustGet(t, "ethz-students").Authgroup, "student-net"},
		{"ethz-students", "username_suffix", mustGet(t, "ethz-students").UsernameSuffix, "@student-net.ethz.ch"},
		{"marburg-students", "authgroup", mustGet(t, "marburg-students").Authgroup, "unimr-vpn-students-Passwort+2FA"},
		{"stuttgart-students", "username_suffix", mustGet(t, "stuttgart-students").UsernameSuffix, "@stud.uni-stuttgart.de"},
		{"ncsu-students", "authgroup", mustGet(t, "ncsu-students").Authgroup, "2-Student"},
		{"uottawa-students", "usergroup", mustGet(t, "uottawa-students").Usergroup, "students"},
		{"hku-students", "username_suffix", mustGet(t, "hku-students").UsernameSuffix, "@connect.hku.hk"},
		// The last step is a link in a list (Change), not a field to type in.
		{"hku", "mfa_pictures", strings.Join(mustGet(t, "hku").MFAPictures, " "), "generic-1.svg generic-2.svg generic-3.svg hku-4.svg"},
		{"hku-students", "mfa_pictures", strings.Join(mustGet(t, "hku-students").MFAPictures, " "), "generic-1.svg generic-2.svg generic-3.svg hku-4.svg"},
		{"kassel-students", "os", mustGet(t, "kassel-students").OS, "win"},
		// The only group the gateway lists.
		{"tamu", "authgroup", mustGet(t, "tamu").Authgroup, "tunnel_all_traffic"},
		{"uwaterloo", "authgroup", mustGet(t, "uwaterloo").Authgroup, "UW-General"},
		// Gateways that refuse the bare login.
		{"uni-jena", "username_suffix", mustGet(t, "uni-jena").UsernameSuffix, "@uni-jena.de"},
		{"uni-weimar", "username_suffix", mustGet(t, "uni-weimar").UsernameSuffix, "@uni-weimar.de"},
		{"thu", "username_suffix", mustGet(t, "thu").UsernameSuffix, "@thu.de"},
		{"tu-braunschweig", "host", mustGet(t, "tu-braunschweig").Host, "vpngate.tu-braunschweig.de"},
		{"tu-braunschweig", "mfa", mustGet(t, "tu-braunschweig").MFA, "duo_push"},
		// One group, password form; the kiz portal opens only on campus or over the VPN.
		{"uni-ulm", "host", mustGet(t, "uni-ulm").Host, "vpn.uni-ulm.de"},
		{"uni-ulm", "authgroup", mustGet(t, "uni-ulm").Authgroup, ""},
		{"uni-ulm", "mfa", mustGet(t, "uni-ulm").MFA, "totp_field"},
	}
	for _, tt := range tests {
		if tt.got != tt.want {
			t.Errorf("%s %s = %q, want %q", tt.id, tt.field, tt.got, tt.want)
		}
	}
}

const entry = `{"id": "example", "name": "Example University", "host": "vpn.example.edu"`

// registryWith is the one-entry registry with extra JSON members, e.g. `"mfa": "sms"`.
func registryWith(extra string) []byte {
	e := entry + "}"
	if extra != "" {
		// Later members win, as in Python's dict(ENTRY, **changes).
		e = entry + ", " + extra + "}"
	}
	return []byte(`{"version": 1, "universities": [` + e + `]}`)
}

func TestNewEntriesDefaultToNoExternalAuth(t *testing.T) {
	if !mustGet(t, "bonn").NoExternalAuth {
		t.Error("bonn without no_external_auth")
	}
	profiles, err := Parse(registryWith(""))
	if err != nil || !profiles[0].NoExternalAuth {
		t.Fatalf("parse = %v, %v", profiles, err)
	}
}

func TestOtherAndUnknownIDs(t *testing.T) {
	other := mustGet(t, "other")
	if other.ID != "other" || other.Host != "" {
		t.Errorf("other = %+v", other)
	}
	if _, ok := Get("nowhere"); ok {
		t.Error("nowhere found")
	}
}

func TestPublicListIsSortedAndHasNoNotes(t *testing.T) {
	entries := PublicList()
	var names []string
	for _, e := range entries {
		names = append(names, strings.ToLower(e.Name))
	}
	if !slices.IsSorted(names) {
		t.Errorf("not sorted: %v", names)
	}
	data, err := json.Marshal(entries) // served as JSON as it is
	if err != nil {
		t.Fatal(err)
	}
	var decoded []map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, e := range decoded {
		if _, ok := e["notes"]; ok {
			t.Fatalf("notes in %v", e["id"])
		}
		if e["aliases"] == nil || e["mfa_steps"] == nil || e["default_domains"] == nil {
			t.Fatalf("null list in %v", e["id"])
		}
	}
}

func TestSearchIgnoresCaseAndUmlautsAndPrefersAnExactID(t *testing.T) {
	tests := []struct {
		query string
		want  []string
	}{
		{"Zürich", []string{"ethz", "ethz-students"}},
		{"zuerich", []string{"ethz", "ethz-students"}},
		{"ethz", []string{"ethz"}},
		{"MÜNSTER", []string{"muenster"}},
		{"fasrc", []string{"harvard-fasrc"}},
		{"bonn", []string{"bonn"}},
		{"Universität Kassel", []string{"kassel", "kassel-students"}},
		{"Bocholt", []string{"w-hs"}},
		{"Uni Heidelberg", []string{"heidelberg"}}, // every word, in any field
		{"uni  bonn", []string{"bonn"}},
		{"   ", []string{}},
	}
	for _, tt := range tests {
		if got := ids(Search(tt.query)); !slices.Equal(got, tt.want) {
			t.Errorf("Search(%q) = %v, want %v", tt.query, got, tt.want)
		}
	}
}

func TestFold(t *testing.T) {
	tests := map[string]string{"Zürich": "zurich", "MÜNSTER": "munster", "ﬁ½": "fi12", "Straße": "stra", "Ærø": "r"}
	for in, want := range tests {
		if got := Fold(in); got != want {
			t.Errorf("Fold(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestReadmeListsEveryUniversity(t *testing.T) {
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range Registry() {
		if !strings.Contains(string(readme), "| "+p.Name+" | "+p.Host+" |") {
			t.Errorf("README misses %s", p.ID)
		}
	}
}

func TestRefusesBrokenEntries(t *testing.T) {
	tests := []struct {
		data []byte
		text string
	}{
		{registryWith(`"mfa": "sms"`), "mfa"},
		{registryWith(`"host": "not a host"`), "VPN address"},
		{registryWith(`"colour": "red"`), "colour"},
		{registryWith(`"id": "other"`), "invalid id"},
		{registryWith(`"id": "Bad_Id"`), "invalid id"},
		{registryWith(`"default_domains": ["localhost"]`), "localhost"},
		{registryWith(`"no_external_auth": "yes"`), "true or false"},
		{registryWith(`"authgroup": "a\"b"`), "quotes"},
		{registryWith(`"name": ""`), "'name' is required"},
		{[]byte(`{"version": 2, "universities": []}`), "version"},
		{[]byte(`{"version": 1, "universities": [` + entry + `}, ` + entry + `}]}`), "duplicate"},
	}
	for _, tt := range tests {
		_, err := Parse(tt.data)
		if err == nil || !strings.Contains(err.Error(), tt.text) {
			t.Errorf("Parse(%s) = %v, want %q", tt.data, err, tt.text)
		}
	}
}

func TestParseMessages(t *testing.T) {
	tests := []struct {
		data []byte
		want string
	}{
		{registryWith(`"colour": "red", "aaa": 1`), "universities.json entry 1: unknown key 'aaa'"},
		{registryWith(`"id": 5`), "universities.json entry 1: invalid id 5"},
		{registryWith(`"id": null`), "universities.json entry 1: invalid id None"},
		{registryWith(`"id": "it's"`), `universities.json entry 1: invalid id "it's"`},
		{registryWith(`"mfa": "sms"`), "example: 'mfa' must be one of none, totp_field, totp_append, duo_push, saml"},
		{registryWith(`"aliases": "x"`), "example: 'aliases' must be a list of text"},
		{registryWith(`"country": 1`), "example: 'country' must be text"},
		{registryWith(`"mfa_steps": ["a", "b"], "mfa_pictures": ["generic-1.svg"]`), "example: 'mfa_pictures' needs one picture per step"},
		{registryWith(`"mfa_steps": ["a"], "mfa_pictures": ["nope.svg"]`), "example: no picture ui/guides/nope.svg"},
		{registryWith(`"mfa_steps": ["a"], "mfa_pictures": ["../index.html"]`), "example: no picture ui/guides/../index.html"},
	}
	for _, tt := range tests {
		if _, err := Parse(tt.data); err == nil || err.Error() != tt.want {
			t.Errorf("Parse(%s) = %v, want %q", tt.data, err, tt.want)
		}
	}
}

func TestCheckFieldNormalizes(t *testing.T) {
	tests := []struct {
		name   string
		value  any
		strict bool
		want   any
	}{
		{"host", " VPN.Example.EDU. ", true, "vpn.example.edu"},
		{"usergroup", "/exchange/", true, "exchange"},
		{"host", "vpn.example.edu:8443", true, "vpn.example.edu:8443"},
		{"host", "https://vpn.example.edu/", false, "https://vpn.example.edu/"},
		// Group names with spaces and plus are fine.
		{"authgroup", "RWTH-VPN (Split Tunnel)", true, "RWTH-VPN (Split Tunnel)"},
		{"authgroup", "unimr-vpn-staff-Passwort+2FA", true, "unimr-vpn-staff-Passwort+2FA"},
	}
	for _, tt := range tests {
		got, err := CheckField(tt.name, tt.value, tt.strict)
		if err != nil || got != tt.want {
			t.Errorf("CheckField(%q, %q) = %v, %v", tt.name, tt.value, got, err)
		}
	}
}

func TestCheckFieldNamesTheField(t *testing.T) {
	tests := []struct {
		name  string
		value any
	}{
		{"host", "vpn example"}, {"host", "vpn.example.edu/staff"}, {"mfa", "sms"}, {"os", "beos"},
		{"usergroup", "a b"}, {"mfa_portal_url", "http://x.example"}, {"authgroup", "a\nb"},
		{"useragent", int64(5)}, {"no_external_auth", "true"}, {"colour", "red"},
		{"host", "vpn.example.edu:0"}, {"host", "vpn.example.edu:65536"}, {"host", "vpn.example.edu:99999"},
	}
	for _, tt := range tests {
		_, err := CheckField(tt.name, tt.value, true)
		var fe *FieldError
		if !errors.As(err, &fe) || fe.Field != tt.name {
			t.Errorf("CheckField(%q, %v) = %v", tt.name, tt.value, err)
		}
	}
}

func TestRepr(t *testing.T) {
	tests := []struct {
		in   any
		want string
	}{
		{"ab", "'ab'"}, {"a'b", `"a'b"`}, {`a'"b`, `'a\'"b'`}, {"a\nb\\", `'a\nb\\'`}, {"\x00é\u200b", "'\\x00é\\u200b'"},
		{nil, "None"}, {true, "True"}, {1.5, "1.5"}, {2.0, "2.0"}, {1e16, "1e+16"}, {0.00001, "1e-05"},
		{json.Number("5"), "5"}, {[]any{"a", int64(1)}, "['a', 1]"},
	}
	for _, tt := range tests {
		if got := Repr(tt.in); got != tt.want {
			t.Errorf("Repr(%#v) = %s, want %s", tt.in, got, tt.want)
		}
	}
}

func TestHandWrittenHostIsNeverAnOption(t *testing.T) {
	// openconnect would read it as an option (--config=FILE), as administrator on Windows.
	for _, host := range []string{"--config=C:/Users/Public/x.conf", "-s", "-"} {
		_, err := CheckField("host", host, false)
		if err == nil {
			t.Errorf("%q accepted", host)
		} else if err.Error() != TextError("host", i18n.T("address.invalid")).Error() {
			t.Errorf("%q: %v", host, err)
		}
	}
	if _, err := CheckField("host", "vpn.example.org", false); err != nil {
		t.Error(err)
	}
}

// A retired id is no longer on the list, and loads as "other".
func TestRetiredAreNotListed(t *testing.T) {
	for _, id := range []string{"fau", "tu-dresden"} {
		if _, ok := Get(id); ok {
			t.Errorf("%s is listed again: drop it from retired", id)
		}
		if p, ok := Retired(id); !ok || p.ID != OtherID || p.Host == "" {
			t.Errorf("%s: %+v %v", id, p, ok)
		}
	}
}

// GW-2: Texas A&M switches its Cisco VPN off on 2026-12-23 (the gateway's own banner). From
// that day, in Texas time, the setup no longer offers it and its gateway's failures say so
// instead of "No internet". A config.toml that names it keeps loading with its settings (Duo,
// the name): the gateway may stay up a while, and the date alone rewrites nothing.
func TestTAMURetiresOnItsDate(t *testing.T) {
	defer func(c func() time.Time) { clock = c }(clock)
	chicago := time.FixedZone("CST", -6*3600)
	before := time.Date(2026, 12, 22, 23, 0, 0, 0, chicago)
	after := time.Date(2026, 12, 23, 0, 30, 0, 0, chicago)
	listed := func() bool {
		return slices.ContainsFunc(PublicList(), func(p PublicProfile) bool { return p.ID == "tamu" })
	}
	clock = func() time.Time { return before }
	if !listed() || len(Search("Texas A&M")) != 1 || len(Search("tamu")) != 1 || GatewayRetired("connect.tamu.edu", before) {
		t.Fatal("retired before its date")
	}
	clock = func() time.Time { return after }
	if listed() || len(Search("Texas A&M")) != 0 || len(Search("tamu")) != 0 {
		t.Fatal("still offered after its date")
	}
	for _, now := range []time.Time{before, after} {
		clock = func() time.Time { return now }
		p, ok := Get("tamu")
		if !ok || p.ID != "tamu" || p.MFA != "duo_push" || p.Name != "Texas A&M University" {
			t.Fatalf("%v: %+v %v", now, p, ok)
		}
		if _, ok := Retired("tamu"); ok {
			t.Fatalf("%v: a date makes tamu \"other\" (config.toml would be rewritten)", now)
		}
	}
	if !GatewayRetired("connect.tamu.edu", after) || !GatewayRetired("Connect.TAMU.edu", after) || GatewayRetired("vpn.fau.de", after) {
		t.Fatal("GatewayRetired")
	}
}

// The date counts in the gateway's time zone, not the machine's: in Germany it is already the
// 23rd seven hours before Texas.
func TestRetirementDateIsTheGatewaysDay(t *testing.T) {
	defer func(c func() time.Time) { clock = c }(clock)
	berlin := time.FixedZone("CET", 3600)
	early := time.Date(2026, 12, 23, 3, 0, 0, 0, berlin) // 22nd, 20:00 in Texas
	late := time.Date(2026, 12, 23, 7, 30, 0, 0, berlin) // 23rd, 00:30 in Texas
	listed := func() bool {
		return slices.ContainsFunc(PublicList(), func(p PublicProfile) bool { return p.ID == "tamu" })
	}
	clock = func() time.Time { return early }
	if GatewayRetired("connect.tamu.edu", early) || !listed() {
		t.Fatal("retired before the day in Texas")
	}
	clock = func() time.Time { return late }
	if !GatewayRetired("connect.tamu.edu", late) || listed() {
		t.Fatal("not retired on the day in Texas")
	}
}
