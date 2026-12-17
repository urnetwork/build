#!/usr/bin/env python3
"""The validator-idle gate's Grafana credential helper, against fixture vaults."""

import base64
import importlib.util
import io
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

sys.dont_write_bytecode = True
HERE = Path(__file__).resolve().parent
HELPER = HERE / "grafana-curl-auth.py"

spec = importlib.util.spec_from_file_location("grafana_curl_auth", HELPER)
auth = importlib.util.module_from_spec(spec)
spec.loader.exec_module(auth)

VAULT = """\
# fixture vault, no real credential
local_port: 3100
postgres:
  hostname: db.example
  password: not-the-admin-password
grafana:
  # the dashboard administrator
  admin_password: {value}
users:
  - name: push
    password: also-not-it
"""


def header(password):
    token = base64.b64encode(("admin:" + password).encode("utf-8")).decode("ascii")
    return 'header = "Authorization: Basic %s"\n' % token


class AdminPassword(unittest.TestCase):
    def test_reads_only_grafana_admin_password_in_each_scalar_form(self):
        for value, expected in (
            ("plain-Secret_1", "plain-Secret_1"),
            ("plain-Secret_1  # a comment", "plain-Secret_1"),
            ("'single ''quoted'' #1'", "single 'quoted' #1"),
            ('"double \\"quoted\\" \\\\ #1" # a comment', 'double "quoted" \\ #1'),
            ('"caf\\u00e9"', "café"),
            ("-dash-start", "-dash-start"),
        ):
            with self.subTest(value=value):
                self.assertEqual(auth.admin_password(VAULT.format(value=value)), expected)

    def test_refuses_values_outside_the_one_line_forms(self):
        for value in (
            "", "|", ">-", "&anchor x", "*alias", "!tag x", "{{ env:GRAFANA_PASSWORD }}",
            "[a, b]", "{a: b}", "~", "null", "a: b", "'unterminated", '"unterminated',
            '"bad \\q escape"', "'quoted' trailing", '"quoted" trailing', "- x",
        ):
            with self.subTest(value=value):
                self.assertIsNone(auth.admin_password(VAULT.format(value=value)))

    def test_refuses_absent_duplicate_nested_and_flow_keys(self):
        self.assertIsNone(auth.admin_password("postgres:\n  password: p\n"))
        self.assertIsNone(auth.admin_password("grafana:\n  other: x\n"))
        self.assertIsNone(auth.admin_password(
            "grafana:\n  admin_password: a\n  admin_password: b\n"))
        self.assertIsNone(auth.admin_password(
            "grafana:\n  ui:\n    admin_password: deeper\n"))
        self.assertIsNone(auth.admin_password("grafana: {admin_password: x}\n"))
        self.assertIsNone(auth.admin_password("admin_password: top-level\n"))
        self.assertIsNone(auth.admin_password("grafana:\n\tadmin_password: tab\n"))
        self.assertIsNone(auth.admin_password(
            "grafana:\n    first: x\n  admin_password: shallower\n"))

    def test_reads_crlf_and_a_later_grafana_section(self):
        text = "minio:\r\n  secret_key: s\r\ngrafana:\r\n  admin_password: crlf\r\n"
        self.assertEqual(auth.admin_password(text), "crlf")


class Main(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory(prefix="grafana-curl-auth-test-")
        self.root = Path(self.temporary.name)

    def tearDown(self):
        self.temporary.cleanup()

    def vault(self, relative, value):
        path = self.root / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(VAULT.format(value=value))
        return path

    def run_main(self, *args):
        output = io.StringIO()
        with mock.patch.object(sys, "stdout", output):
            code = auth.main(list(args))
        return code, output.getvalue()

    def test_prints_one_header_from_the_first_present_candidate(self):
        absent = self.root / "vault" / "grafana.yml"
        env = self.vault("vault/main/grafana.yml", "env-password")
        shared = self.vault("vault/all/grafana.yml", "shared-password")
        code, output = self.run_main(str(absent), str(env), str(shared))
        self.assertEqual((code, output), (0, header("env-password")))
        self.assertNotIn("env-password", output)

    def test_check_validates_without_output(self):
        env = self.vault("vault/main/grafana.yml", "env-password")
        self.assertEqual(self.run_main("--check", str(env)), (0, ""))
        broken = self.vault("vault/all/grafana.yml", "|")
        self.assertEqual(self.run_main("--check", str(broken)), (1, ""))

    def test_missing_unreadable_and_control_character_vaults_print_nothing(self):
        self.assertEqual(self.run_main(str(self.root / "absent.yml")), (1, ""))
        directory = self.root / "vault" / "grafana.yml"
        directory.mkdir(parents=True)
        self.assertEqual(self.run_main(str(directory), str(self.vault("other.yml", "x"))), (1, ""))
        control = self.vault("control.yml", '"tab\\there"')
        self.assertEqual(self.run_main(str(control)), (1, ""))
        binary = self.root / "binary.yml"
        binary.write_bytes(b"grafana:\n  admin_password: \xff\n")
        self.assertEqual(self.run_main(str(binary)), (1, ""))
        self.assertEqual(self.run_main(), (64, ""))

    def test_isolated_interpreter_runs_the_file_as_the_gate_does(self):
        env = self.vault("vault/main/grafana.yml", "'it''s'")
        result = subprocess.run(
            [sys.executable, "-I", "-B", str(HELPER), str(env)],
            capture_output=True, text=True, check=False)
        self.assertEqual((result.returncode, result.stdout, result.stderr),
                         (0, header("it's"), ""))


if __name__ == "__main__":
    unittest.main()
