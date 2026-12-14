import copy
import json
import re
import tempfile
import unittest
from dataclasses import asdict
from pathlib import Path

from uni_vpn import config, detect, i18n, messages
from uni_vpn import universities as unis

from tests.test_daemon import DaemonHarness
from tests.test_httpapi import http

UI = (Path(i18n.__file__).parent / "ui" / "index.html").read_text(encoding="utf-8")
PLACEHOLDER = re.compile(r"\{(\w+)\}")
HEADERS = {"X-Uni-VPN": "1", "Content-Type": "application/json"}


def placeholders(text: str) -> set[str]:
    return set(PLACEHOLDER.findall(text))


class CatalogTests(unittest.TestCase):
    def test_every_language_has_every_key_with_the_same_placeholders(self):
        source = {k: v for k, v in i18n.catalog("en").items() if not k.startswith("uni.")}
        for code in i18n.CODES:
            with self.subTest(code=code):
                cat = i18n.catalog(code)
                own = {k for k in cat if not k.startswith("uni.")}
                self.assertEqual(own, set(source))
                for key, text in source.items():
                    self.assertEqual(placeholders(cat[key]), placeholders(text), key)
                    self.assertTrue(cat[key].strip(), key)

    def test_the_app_never_asks_for_a_command(self):
        # Anyone must manage with clicks alone.
        command = re.compile(r"uni-vpn (service|doctor|password|totp|log|setup|update|status)\b|\b(run|Run):")
        for code in i18n.CODES:
            for key, text in i18n.catalog(code).items():
                self.assertIsNone(command.search(text), (code, key))

    def test_university_steps_match_the_list(self):
        for code in i18n.CODES:
            for key, text in i18n.catalog(code).items():
                if not key.startswith("uni."):
                    continue
                with self.subTest(code=code, key=key):
                    if key.endswith(".sign_in"):
                        continue
                    _, uid, kind, number = key.split(".")
                    self.assertEqual(kind, "mfa")
                    steps = unis.get(uid).mfa_steps
                    self.assertLessEqual(int(number), len(steps))
                    self.assertEqual(placeholders(text), placeholders(steps[int(number) - 1]))

    def test_sign_in_texts_are_for_listed_universities_in_every_language(self):
        # The page, Android and iPhone show uni.<id>.sign_in instead of "the same as for email".
        texts = {k for k in i18n.catalog("en") if k.startswith("uni.")}
        self.assertTrue(texts)
        for key in texts:
            _, uid, kind = key.split(".")
            self.assertEqual(kind, "sign_in")
            self.assertIn(uid, unis.registry(), key)
        for code in i18n.CODES:
            with self.subTest(code=code):
                cat = i18n.catalog(code)
                self.assertEqual({k for k in cat if k.endswith(".sign_in") and k.startswith("uni.")}, texts)
                self.assertFalse(any(placeholders(cat[k]) for k in texts))

    def test_translated_universities_have_all_their_steps(self):
        for code in i18n.CODES[1:]:
            cat = i18n.catalog(code)
            for profile in unis.registry().values():
                keys = [f"uni.{profile.id}.mfa.{n}" for n in range(1, len(profile.mfa_steps) + 1)]
                present = [key in cat for key in keys]
                self.assertIn(set(present) or {True}, ({True}, {False}), (code, profile.id))

    def test_every_key_the_app_uses_exists(self):
        source = i18n.catalog("en")
        used = set(re.findall(r'data-t(?:-placeholder|-label)?="([^"]+)"', UI))
        used |= set(re.findall(r'\bt\("([a-z_.]+[a-z])"', UI))
        used |= {"look." + state for state in re.findall(r"(\w+):", re.search(r"const LOOK = \{([^}]*)\}", UI).group(1))}
        used |= {f"setup.generic_step.{n}" for n in (1, 2, 3)}
        used |= {"settings.domain_count.one", "settings.domain_count.other"}
        self.assertEqual(used - set(source), set())
        self.assertGreater(len(used), 60)

    def test_every_key_the_android_app_uses_exists(self):
        # And the iPhone app's: the same keys, written the same way (t("...")).
        source = i18n.catalog("en")
        apps = Path(i18n.__file__).parent.parent / "app"
        android = [p for p in (apps / "android" / "app" / "src" / "main").rglob("*.kt")]
        ios = [p for p in (apps / "ios").rglob("*.swift") if "Tests" not in p.relative_to(apps / "ios").parts]
        for name, files, extra in (("android", android, set()), ("ios", ios, {"phone.camera_use"})):
            with self.subTest(app=name):
                code = "\n".join(p.read_text(encoding="utf-8") for p in files)
                used = set(re.findall(r'\bt\("([a-z_.]+[a-z])"', code)) | extra
                used |= {"look." + state for state in ("connected", "connecting", "disconnecting", "idle", "offline",
                                                       "blocked", "auth_failed", "keyring", "error")}
                used |= {f"setup.mfa.{m}" for m in ("none", "totp_field", "totp_append", "duo_push")}
                self.assertEqual(used - set(source), set())
                self.assertGreater(len(used), 50)

    def test_android_texts_without_the_core_are_the_cores(self):
        # Shown when the core cannot answer (App.kt), so from the app's own resources: the same
        # words as the core's catalogs.
        res = Path(i18n.__file__).parent.parent / "app" / "android" / "app" / "src" / "main" / "res"
        folders = {"en": "values", "de": "values-de", "fr": "values-fr", "es": "values-es",
                   "zh-Hans": "values-zh-rCN", "zh-Hant": "values-zh-rTW"}
        self.assertEqual(set(folders), set(i18n.CODES))
        for lang, folder in folders.items():
            xml = (res / folder / "strings.xml").read_text(encoding="utf-8")
            texts = {m.group(1): m.group(2).replace("\\'", "'")
                     for m in re.finditer(r'<string name="(\w+)"[^>]*>([^<]*)</string>', xml)}
            for name, key in (("port_in_use", "phone.msg.port_in_use"), ("not_running", "phone.msg.not_running"),
                              ("update", "phone.update"), ("on", "phone.on"), ("off", "phone.off")):
                with self.subTest(lang=lang, text=name):
                    self.assertEqual(texts.get(name), i18n.catalog(lang)[key])

    def test_phones_never_speak_of_the_computer(self):
        # The phones show phone.<key> where there is one (Strings.kt, Strings.swift). Their
        # secrets file failing to save shows the keyring's message too (keyringFailed).
        source = i18n.catalog("en")
        missing = [key for key, text in source.items() if key.startswith(("msg.", "enroll.")) and "computer" in text
                   and "phone." + key not in source]
        self.assertEqual(missing, [])

    def test_languages_are_named_in_their_own_language(self):
        self.assertEqual(dict(i18n.LANGUAGES)["de"], "Deutsch")
        self.assertEqual(i18n.CODES[0], "en")
        self.assertEqual(set(i18n.catalogs()["catalogs"]), set(i18n.CODES))


class TextTests(unittest.TestCase):
    def test_is_the_english_text(self):
        text = i18n.t("domains.not_hostname", line=3, text="x y")
        self.assertEqual(text, 'Line 3: "x y" is not a website')
        self.assertIsInstance(text, str)
        self.assertEqual(i18n.as_json(text), {"key": "domains.not_hostname", "args": {"line": 3, "text": "x y"}})
        self.assertEqual(i18n.as_json(messages.PORT_IN_USE), {"key": "msg.port_in_use", "args": {}})
        self.assertIsNone(i18n.as_json("plain"))

    def test_nested_and_lists(self):
        text = i18n.t("detect.unreachable", host=i18n.t("setup.not_listed"))
        self.assertEqual(text, "Can't reach Not listed")
        self.assertEqual(i18n.as_json(text)["args"]["host"], {"key": "setup.not_listed", "args": {}})
        lines = i18n.t("app.lines", lines=[i18n.t("domains.not_hostname", line=2, text="a b"), "plain"])
        self.assertEqual(lines, 'Line 2: "a b" is not a website\nplain')
        self.assertEqual(i18n.as_json(lines)["args"]["lines"][1], "plain")

    def test_survives_copies_and_exceptions(self):
        text = i18n.t("totp.algorithm", algorithm="MD5")
        self.assertEqual(i18n.as_json(copy.deepcopy(text)), i18n.as_json(text))
        self.assertEqual(i18n.of(ValueError(text)).key, "totp.algorithm")
        self.assertEqual(i18n.of(ValueError("x")), "x")
        result = detect.Detection(host="h", error=detect.NOT_CISCO)
        self.assertEqual(result.as_dict()["error_t"], {"key": "detect.not_cisco", "args": {}})
        self.assertEqual(asdict(result)["error"], detect.NOT_CISCO)


class NegotiateTests(unittest.TestCase):
    def test_like_the_page(self):
        self.assertEqual(i18n.negotiate("", "de-DE,en"), "de")
        self.assertEqual(i18n.negotiate("", "ja-JP,fr-CA"), "fr")
        self.assertEqual(i18n.negotiate("", "zh-Hant-HK"), "zh-Hant")
        self.assertEqual(i18n.negotiate("", "zh_HK"), "zh-Hant")
        self.assertEqual(i18n.negotiate("", "zh-Hans-HK"), "zh-Hans")
        self.assertEqual(i18n.negotiate("", "zh-CN"), "zh-Hans")
        self.assertEqual(i18n.negotiate("", "ja"), "en")
        self.assertEqual(i18n.negotiate("es", "de"), "es")

    def test_menu_has_every_state_and_item(self):
        menu = i18n.menu("de")
        self.assertEqual(menu["menu.connect"], "Verbinden")
        self.assertEqual(menu["look.idle"], "Nicht verbunden")
        self.assertNotIn("settings.title", menu)


class ConfigTests(unittest.TestCase):
    def test_language_key(self):
        path = Path(tempfile.mkdtemp()) / "config.toml"
        config.write_initial(path, "u")
        self.assertEqual(config.load(path).language, "")
        config.set_values(path, {"language": "zh-Hant"})
        self.assertEqual(config.load(path).language, "zh-Hant")
        config.set_values(path, {"language": "xx"})
        with self.assertRaises(config.ConfigError):
            config.load(path)


class ApiTests(DaemonHarness):
    async def test_locales_and_message_keys(self):
        await self.start_daemon()
        status, _, payload = await http(self.cfg.http_port, "GET", "/locales.json")
        self.assertEqual(status, 200)
        data = json.loads(payload)
        self.assertEqual(data["languages"][0], ["en", "English"])
        self.assertEqual(data["catalogs"]["fr"]["settings.language"], "Langue")
        state = json.loads((await http(self.cfg.http_port, "GET", "/status.json"))[2])
        self.assertEqual(state["language"], "")
        self.assertEqual(state["message_t"]["key"], "msg.not_connected")
        self.assertEqual(state["message_id"], "not_connected")

    async def test_menu_for_the_native_app(self):
        await self.start_daemon()
        state = json.loads((await http(self.cfg.http_port, "GET", "/status.json?menu=fr-CA%2Cen"))[2])
        self.assertEqual(state["menu"]["menu.disconnect"], "Se déconnecter")
        self.assertNotIn("menu", json.loads((await http(self.cfg.http_port, "GET", "/status.json"))[2]))

    async def test_language_setting(self):
        path = Path(tempfile.mkdtemp()) / "config.toml"
        config.write_initial(path, "u")
        d = await self.start_daemon(config_path=path)
        status, _, _ = await http(self.cfg.http_port, "POST", "/api/language", HEADERS, b'{"language": "de"}')
        self.assertEqual(status, 200)
        self.assertEqual(config.load(path).language, "de")
        self.assertEqual(d.status()["language"], "de")
        status, _, _ = await http(self.cfg.http_port, "POST", "/api/language", HEADERS, b'{"language": "xx"}')
        self.assertEqual(status, 400)
        status, _, _ = await http(self.cfg.http_port, "POST", "/api/language", HEADERS, b'{"language": ""}')
        self.assertEqual(status, 200)
        self.assertEqual(config.load(path).language, "")

    async def test_language_needs_a_config(self):
        await self.start_daemon(config_path=Path(tempfile.mkdtemp()) / "none.toml")
        status, _, payload = await http(self.cfg.http_port, "POST", "/api/language", HEADERS, b'{"language": "de"}')
        self.assertEqual(status, 409)
        self.assertEqual(json.loads(payload)["error_t"]["key"], "setup.finish_first")

    async def test_setup_errors_carry_keys(self):
        await self.start_daemon()
        body = json.dumps({"user": "u", "password": "pw", "secret": "nope"}).encode()
        status, _, payload = await http(self.cfg.http_port, "POST", "/api/setup", HEADERS, body)
        self.assertEqual(status, 400)
        answer = json.loads(payload)
        self.assertEqual(answer["field"], "totp")
        self.assertTrue(answer["error_t"]["key"].startswith("totp."))
