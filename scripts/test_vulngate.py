#!/usr/bin/env python3
"""Tests for scripts/vulngate.py; no network and no scanner run."""
import datetime
import importlib.util
import json
import tempfile
import unittest
from pathlib import Path

SPEC = importlib.util.spec_from_file_location("vulngate", Path(__file__).with_name("vulngate.py"))
vulngate = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(vulngate)

TODAY = datetime.date(2026, 11, 28)


def accepted_file(entries):
    handle = tempfile.NamedTemporaryFile("w", suffix=".json", delete=False, encoding="utf-8")
    json.dump({"schemaVersion": 1, "accepted": entries}, handle)
    handle.close()
    return handle.name


def go_entry(osv, module, expires="2027-01-31"):
    return {"ecosystem": "go", "id": osv, "module": module, "expires": expires, "reason": "pending fix"}


def finding(osv, module, function=None, fixed="v1.0.1"):
    frame = {"module": module, "version": "v1.0.0"}
    if function:
        frame.update(package=module + "/p", function=function)
    return {"finding": {"osv": osv, "fixed_version": fixed, "trace": [frame]}}


class DecodeTest(unittest.TestCase):
    def test_stream_of_objects(self):
        raw = '{"config": {}}\n{\n "progress": {}\n}\n' + json.dumps(finding("GO-1", "m"))
        self.assertEqual(len(vulngate.decode_stream(raw)), 3)


class AcceptedTest(unittest.TestCase):
    def test_expired_entry_is_a_failure_and_not_accepted(self):
        path = accepted_file([go_entry("GO-1", "stdlib", "2026-11-27"), go_entry("GO-2", "stdlib")])
        entries, problems = vulngate.load_accepted(path, TODAY)
        self.assertEqual(set(entries), {("go", "GO-2", "stdlib")})
        self.assertEqual(len(problems), 1)
        self.assertIn("expired", problems[0])

    def test_go_entry_needs_module_and_npm_entry_none(self):
        for bad in ({"ecosystem": "go", "id": "GO-1", "expires": "2027-01-01", "reason": "r"},
                    {"ecosystem": "npm", "id": "x", "module": "x", "expires": "2027-01-01", "reason": "r"},
                    {"ecosystem": "go", "id": "GO-1", "module": "m", "expires": "soon", "reason": "r"},
                    {"ecosystem": "pip", "id": "x", "expires": "2027-01-01", "reason": "r"}):
            with self.assertRaises(vulngate.GateError):
                vulngate.load_accepted(accepted_file([bad]), TODAY)

    def test_duplicate_rejected(self):
        with self.assertRaises(vulngate.GateError):
            vulngate.load_accepted(accepted_file([go_entry("GO-1", "m"), go_entry("GO-1", "m")]), TODAY)

    def test_missing_file_accepts_nothing(self):
        self.assertEqual(vulngate.load_accepted("/nonexistent/accepted.json", TODAY), ({}, []))


class EvaluateGoTest(unittest.TestCase):
    def test_only_called_findings_block(self):
        findings = vulngate.go_findings([finding("GO-1", "golang.org/x/a"),
                                         finding("GO-2", "golang.org/x/b", function="F")])
        blocking, hits, info = vulngate.evaluate_go(findings, {})
        self.assertEqual([line.split()[0] for line in blocking], ["GO-2"])
        self.assertEqual(hits, [])
        self.assertEqual([line.split()[0] for line in info], ["GO-1"])

    def test_acceptance_of_one_module_does_not_hide_another(self):
        findings = vulngate.go_findings([finding("GO-1", "stdlib", function="F"),
                                         finding("GO-1", "golang.org/x/net", function="G")])
        accepted = {("go", "GO-1", "stdlib"): {}}
        blocking, hits, _ = vulngate.evaluate_go(findings, accepted)
        self.assertEqual(len(blocking), 1)
        accepted[("go", "GO-1", "golang.org/x/net")] = {}
        blocking, hits, _ = vulngate.evaluate_go(findings, accepted)
        self.assertEqual((len(blocking), len(hits)), (0, 1))

    def test_stale_acceptance_is_reported(self):
        accepted = {("go", "GO-9", "stdlib"): {}, ("go", "GO-1", "stdlib"): {}}
        lines = vulngate.stale(accepted, "go", {("GO-1", "stdlib")})
        self.assertEqual(len(lines), 1)
        self.assertIn("GO-9", lines[0])


class EvaluateNpmTest(unittest.TestCase):
    REPORT = {"vulnerabilities": {"a": {"severity": "high", "range": "<2"},
                                  "b": {"severity": "moderate", "range": "<3"},
                                  "c": {"severity": "critical", "range": "*"}}}

    def test_production_high_and_critical_block(self):
        blocking, hits, info = vulngate.evaluate_npm(self.REPORT, {("npm", "c", ""): {}}, True)
        self.assertEqual([line.split()[0] for line in blocking], ["a"])
        self.assertEqual([line.split()[0] for line in hits], ["c"])
        self.assertEqual([line.split()[0] for line in info], ["b"])

    def test_development_only_never_blocks(self):
        blocking, hits, info = vulngate.evaluate_npm(self.REPORT, {}, False)
        self.assertEqual((blocking, hits, len(info)), ([], [], 3))


class RepositoryListTest(unittest.TestCase):
    def test_checked_in_acceptances_are_valid_and_dated(self):
        entries, _ = vulngate.load_accepted(vulngate.ACCEPTED, datetime.date(2000, 1, 1))
        for entry in entries.values():
            expires = datetime.date.fromisoformat(entry["expires"])
            # Acceptances stay short-lived: at most a year from today's list.
            self.assertLessEqual((expires - datetime.date.today()).days, 366)


if __name__ == "__main__":
    unittest.main()
