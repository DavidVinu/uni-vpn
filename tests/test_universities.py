import copy
import json
import re
import unittest
from datetime import datetime, timedelta, timezone
from pathlib import Path
from unittest import mock

from uni_vpn import universities as unis

ENTRY = {"id": "example", "name": "Example University", "host": "vpn.example.edu"}


def registry_with(**changes):
    entry = dict(ENTRY, **changes)
    return {"version": 1, "universities": [entry]}


class RegistryTests(unittest.TestCase):
    def test_shipped_registry_loads(self):
        profiles = unis.load()
        self.assertEqual(set(profiles), {
            "heidelberg", "ethz", "ethz-students", "bremen", "muenster", "marburg", "marburg-students", "stanford",
            "harvard-fasrc", "stuttgart", "stuttgart-students",
            "bonn", "mannheim", "kassel", "kassel-students", "fu-berlin", "oxford", "tamu", "ucf", "osu", "utexas",
            "asu", "ufl", "umn", "uiuc", "uga", "unc", "ncsu", "ncsu-students", "uwaterloo", "uottawa",
            "uottawa-students", "carleton", "hku", "hku-students", "ugr", "uni-halle",
            "hs-flensburg", "w-hs", "hs-offenburg", "uni-hamburg", "uni-jena", "uni-weimar", "th-koeln", "thu", "uni-ulm",
            "tu-braunschweig"})

    def test_heidelberg_keeps_todays_values(self):
        hd = unis.get("heidelberg")
        self.assertEqual(hd.host, "vpn-ac.uni-heidelberg.de")
        self.assertEqual(hd.useragent, "AnyConnect Linux_64 5.1.18.314")
        self.assertEqual(hd.mfa, "totp_field")
        self.assertFalse(hd.no_external_auth, "today's command line has no --no-external-auth")
        self.assertEqual((hd.usergroup, hd.authgroup, hd.username_suffix, hd.os), ("", "", "", ""))
        self.assertEqual(hd.mfa_portal_url, "https://mfa.uni-heidelberg.de/")
        self.assertEqual(hd.default_domains,
                         ("sogo.uni-heidelberg.de", "elearning-med.uni-heidelberg.de", "cip.dmed.uni-heidelberg.de",
                          "heico.uni-heidelberg.de", "moodle.uni-heidelberg.de", "yoki.urz.uni-heidelberg.de",
                          "m365.urz.uni-heidelberg.de", "lsf.uni-heidelberg.de", "telefonbuch.uni-heidelberg.de",
                          "heibot-it.urz.uni-heidelberg.de", "doktoranden.uni-heidelberg.de",
                          "myprint.uni-heidelberg.de"))
        self.assertIn("{portal}", hd.mfa_steps[0])

    def test_only_heidelberg_is_verified(self):
        self.assertEqual([p.id for p in unis.registry().values() if p.verified], ["heidelberg"])

    def test_saml_universities_are_marked(self):
        self.assertEqual(sorted(p.id for p in unis.registry().values() if p.mfa == "saml"),
                         ["asu", "carleton", "fu-berlin", "hs-offenburg", "kassel", "kassel-students", "oxford",
                          "th-koeln", "ucf", "uga", "unc", "uni-hamburg", "utexas"])

    def test_profiles_from_the_probes(self):
        self.assertEqual(unis.get("marburg").authgroup, "unimr-vpn-staff-Passwort+2FA")
        self.assertEqual(unis.get("marburg").mfa, "totp_append")
        self.assertEqual(unis.get("stanford").authgroup, "Stanford-Full")
        self.assertEqual(unis.get("stanford").mfa, "duo_push")
        self.assertEqual(unis.get("ethz").username_suffix, "@staff-net.ethz.ch")
        self.assertEqual(unis.get("kassel").os, "win")
        self.assertEqual(unis.get("umn").host, "tc-vpn-1.vpn.umn.edu")
        # The full tunnel: library publishers see a university address only through it.
        self.assertEqual(unis.get("umn").authgroup, "AnyConnect-UofMvpnFull")
        self.assertEqual(unis.get("uiuc").authgroup, "OpenConnect2 (All)")
        self.assertEqual(unis.get("ugr").mfa, "totp_field")
        for uni_id, group in [("bremen", "Tunnel-All-Traffic"), ("mannheim", "WebVPN"),
                              ("ncsu", "1-Faculty-and-Staff"), ("uni-halle", "VPN"), ("w-hs", "VPN+MFA")]:
            self.assertEqual(unis.get(uni_id).authgroup, group)
        self.assertEqual(unis.get("hku").mfa, "totp_field")
        self.assertEqual(unis.get("hku").username_suffix, "@hku.hk")
        # Students sign in with their own group, user name ending or second factor.
        for uni_id, field, value in [("ethz-students", "authgroup", "student-net"),
                                     ("ethz-students", "username_suffix", "@student-net.ethz.ch"),
                                     ("marburg-students", "authgroup", "unimr-vpn-students-Passwort+2FA"),
                                     ("stuttgart-students", "username_suffix", "@stud.uni-stuttgart.de"),
                                     ("ncsu-students", "authgroup", "2-Student"),
                                     ("uottawa-students", "usergroup", "students"),
                                     ("hku-students", "username_suffix", "@connect.hku.hk"),
                                     ("kassel-students", "os", "win"),
                                     # The only group the gateway lists.
                                     ("tamu", "authgroup", "tunnel_all_traffic"),
                                     ("uwaterloo", "authgroup", "UW-General")]:
            self.assertEqual(getattr(unis.get(uni_id), field), value, uni_id)
        for uni_id, suffix in [("uni-jena", "@uni-jena.de"), ("uni-weimar", "@uni-weimar.de"), ("thu", "@thu.de")]:
            self.assertEqual(unis.get(uni_id).username_suffix, suffix)
        self.assertEqual(unis.get("tu-braunschweig").host, "vpngate.tu-braunschweig.de")
        self.assertEqual(unis.get("tu-braunschweig").mfa, "duo_push")

    def test_new_entries_default_to_no_external_auth(self):
        self.assertTrue(unis.get("bonn").no_external_auth)
        self.assertTrue(unis.parse(registry_with())["example"].no_external_auth)

    def test_other_and_unknown_ids(self):
        self.assertEqual(unis.get("other").id, "other")
        self.assertEqual(unis.get("other").host, "")
        self.assertIsNone(unis.get("nowhere"))

    def test_public_list_is_sorted_and_has_no_notes(self):
        entries = unis.public_list()
        names = [e["name"].lower() for e in entries]
        self.assertEqual(names, sorted(names))
        self.assertFalse([e for e in entries if "notes" in e])
        json.dumps(entries)  # served as JSON as it is

    def test_search_ignores_case_and_umlauts_and_prefers_an_exact_id(self):
        self.assertEqual([p.id for p in unis.search("Zürich")], ["ethz", "ethz-students"])
        self.assertEqual([p.id for p in unis.search("zuerich")], ["ethz", "ethz-students"])
        self.assertEqual([p.id for p in unis.search("ethz")], ["ethz"])
        self.assertEqual([p.id for p in unis.search("MÜNSTER")], ["muenster"])
        self.assertEqual([p.id for p in unis.search("fasrc")], ["harvard-fasrc"])
        self.assertEqual([p.id for p in unis.search("bonn")], ["bonn"])
        self.assertEqual([p.id for p in unis.search("Universität Kassel")], ["kassel", "kassel-students"])
        self.assertEqual([p.id for p in unis.search("Bocholt")], ["w-hs"])
        self.assertEqual(unis.search("   "), [])



class RetiringTests(unittest.TestCase):
    """GW-2: Texas A&M switches its Cisco VPN off on 2026-12-23, in Texas time (as the Go core)."""

    CHICAGO = timezone(timedelta(hours=-6))

    def at(self, when):
        patcher = mock.patch.object(unis, "clock", lambda: when)
        patcher.start()
        self.addCleanup(patcher.stop)

    def listed(self):
        return any(e["id"] == "tamu" for e in unis.public_list())

    def test_listed_before_its_day(self):
        before = datetime(2026, 12, 22, 23, 0, tzinfo=self.CHICAGO)
        self.at(before)
        self.assertTrue(self.listed())
        self.assertEqual([p.id for p in unis.search("tamu")], ["tamu"])
        self.assertEqual([p.id for p in unis.search("Texas A&M")], ["tamu"])
        self.assertFalse(unis.gateway_retired("connect.tamu.edu", before))

    def test_not_offered_after_its_day_but_still_loads(self):
        after = datetime(2026, 12, 23, 0, 30, tzinfo=self.CHICAGO)
        self.at(after)
        self.assertFalse(self.listed())
        self.assertEqual(unis.search("tamu"), [])
        self.assertEqual(unis.search("Texas A&M"), [])
        tamu = unis.get("tamu")
        self.assertEqual((tamu.id, tamu.mfa), ("tamu", "duo_push"))
        self.assertTrue(unis.gateway_retired("Connect.TAMU.edu", after))
        self.assertFalse(unis.gateway_retired("vpn.fau.de", after))

    def test_the_day_is_the_gateways(self):
        berlin = timezone(timedelta(hours=1))
        self.assertFalse(unis.gateway_retired("connect.tamu.edu", datetime(2026, 12, 23, 3, 0, tzinfo=berlin)))
        self.assertTrue(unis.gateway_retired("connect.tamu.edu", datetime(2026, 12, 23, 7, 30, tzinfo=berlin)))

    def test_same_table_as_the_go_core(self):
        source = (Path(__file__).parent.parent / "internal" / "universities" / "universities.go").read_text(encoding="utf-8")
        table = source[source.index("var retiring = "):]
        table = table[:table.index("\n}\n")]
        found = {uid: (day, -int(hours) if sign == "-" else int(hours))
                 for uid, day, sign, hours in re.findall(
                     r'"([a-z0-9-]+)": \{"(\d{4}-\d\d-\d\d)", time\.FixedZone\("\w+", (-?)(\d+)\*3600\)\}', table)}
        self.assertTrue(found)
        self.assertEqual(found, {uid: (day, int(zone.utcoffset(None).total_seconds() // 3600))
                                 for uid, (day, zone) in unis.RETIRING.items()})

class ReadmeTests(unittest.TestCase):
    def test_readme_lists_every_university(self):
        readme = (Path(__file__).parent.parent / "README.md").read_text(encoding="utf-8")
        for profile in unis.registry().values():
            self.assertIn(f"| {profile.name} | {profile.host} |", readme, profile.id)


class ParseTests(unittest.TestCase):
    def assert_refused(self, data, text):
        with self.assertRaises(ValueError) as cm:
            unis.parse(data)
        self.assertIn(text, str(cm.exception))

    def test_refuses_broken_entries(self):
        self.assert_refused(registry_with(mfa="sms"), "mfa")
        self.assert_refused(registry_with(host="not a host"), "VPN address")
        self.assert_refused(registry_with(colour="red"), "colour")
        self.assert_refused(registry_with(id="other"), "invalid id")
        self.assert_refused(registry_with(id="Bad_Id"), "invalid id")
        self.assert_refused(registry_with(default_domains=["localhost"]), "localhost")
        self.assert_refused(registry_with(no_external_auth="yes"), "true or false")
        self.assert_refused(registry_with(authgroup='a"b'), "quotes")
        self.assert_refused(registry_with(name=""), "'name' is required")
        self.assert_refused({"version": 2, "universities": []}, "version")

    def test_refuses_duplicate_ids(self):
        data = registry_with()
        data["universities"].append(copy.deepcopy(data["universities"][0]))
        self.assert_refused(data, "duplicate")


class CheckFieldTests(unittest.TestCase):
    def test_normalizes_and_names_the_field(self):
        self.assertEqual(unis.check_field("host", " VPN.Example.EDU. "), "vpn.example.edu")
        self.assertEqual(unis.check_field("usergroup", "/exchange/"), "exchange")
        self.assertEqual(unis.check_field("host", "vpn.example.edu:8443"), "vpn.example.edu:8443")
        self.assertEqual(unis.check_field("host", "https://vpn.example.edu/", strict=False), "https://vpn.example.edu/")
        for name, value in (("host", "vpn example"), ("host", "vpn.example.edu/staff"), ("mfa", "sms"), ("os", "beos"), ("usergroup", "a b"),
                            ("mfa_portal_url", "http://x.example"), ("authgroup", "a\nb"), ("useragent", 5),
                            ("no_external_auth", "true"), ("colour", "red")):
            with self.assertRaises(unis.FieldError) as cm:
                unis.check_field(name, value)
            self.assertEqual(cm.exception.field, name)

    def test_group_names_with_spaces_and_plus_are_fine(self):
        self.assertEqual(unis.check_field("authgroup", "RWTH-VPN (Split Tunnel)"), "RWTH-VPN (Split Tunnel)")
        self.assertEqual(unis.check_field("authgroup", "unimr-vpn-staff-Passwort+2FA"), "unimr-vpn-staff-Passwort+2FA")


if __name__ == "__main__":
    unittest.main()
