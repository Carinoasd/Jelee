#!/usr/bin/env python3
"""Dependency vulnerability gate (G30.1, G38).

`go` runs the pinned govulncheck (tools/vulncheck) in source mode and fails on
every vulnerability the code actually calls (symbol-level finding) that is not
in tools/vulncheck/accepted.json or whose acceptance has expired. Module- and
package-level findings that the code never calls are reported only.

`npm` runs `npm audit --omit=dev` on the workspace lock file and fails on
production dependencies at the high or critical level that are not accepted.
Development-only advisories are reported only: they never reach the shipped
bundle.

Both need the network (vuln.go.dev, the npm registry). The gate is not part of
`make lint`, so offline development is unaffected; when the database cannot be
reached the command exits 2 with `vuln_source_unavailable` instead of passing.
"""
import argparse
import datetime
import json
import os
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
ACCEPTED = ROOT / "tools/vulncheck/accepted.json"
BLOCKING_NPM = {"high", "critical"}


class GateError(Exception):
    pass


def decode_stream(raw):
    """govulncheck -format json prints a stream of JSON objects."""
    decoder, index, out = json.JSONDecoder(), 0, []
    while index < len(raw):
        while index < len(raw) and raw[index].isspace():
            index += 1
        if index >= len(raw):
            break
        value, index = decoder.raw_decode(raw, index)
        out.append(value)
    return out


def load_accepted(path, today):
    try:
        data = json.loads(Path(path).read_text(encoding="utf-8"))
    except FileNotFoundError:
        return {}, []
    entries, problems = {}, []
    if data.get("schemaVersion") != 1 or not isinstance(data.get("accepted"), list):
        raise GateError("accepted_schema")
    for entry in data["accepted"]:
        # Go entries name the module too: one OSV id can cover both the
        # standard library and golang.org/x/net, and accepting the first must
        # not hide the second.
        key = (entry.get("ecosystem"), entry.get("id"), entry.get("module", ""))
        if (key[0] not in ("go", "npm") or not entry.get("id") or not entry.get("reason")
                or (key[0] == "go") != bool(key[2])):
            raise GateError("accepted_entry")
        try:
            expires = datetime.date.fromisoformat(entry["expires"])
        except (KeyError, TypeError, ValueError):
            raise GateError("accepted_expiry") from None
        if key in entries:
            raise GateError("accepted_duplicate")
        if expires < today:
            problems.append("%s %s: acceptance expired on %s" % (key[0], key[1], expires.isoformat()))
            continue
        entries[key] = entry
    return entries, problems


def go_findings(objects):
    """Return {osv id: {modules, fixed, reachable}} from govulncheck output."""
    result = {}
    for obj in objects:
        finding = obj.get("finding")
        if not finding or not finding.get("trace"):
            continue
        frame = finding["trace"][0]
        item = result.setdefault(finding["osv"], {"modules": set(), "fixed": set(), "reachable": set()})
        item["modules"].add(frame.get("module", ""))
        if finding.get("fixed_version"):
            item["fixed"].add(finding["fixed_version"])
        if frame.get("function"):
            item["reachable"].add(frame.get("module", ""))
    return result


def evaluate_go(findings, accepted):
    blocking, accepted_hits, informational = [], [], []
    for osv in sorted(findings):
        item = findings[osv]
        line = "%s in %s (fixed in %s)" % (osv, ",".join(sorted(item["modules"])),
                                           ",".join(sorted(item["fixed"])) or "no fix")
        if not item["reachable"]:
            informational.append(line)
        elif all(("go", osv, module) in accepted for module in item["reachable"]):
            accepted_hits.append(line)
        else:
            blocking.append(line)
    return blocking, accepted_hits, informational


def evaluate_npm(report, accepted, prod):
    blocking, accepted_hits, informational = [], [], []
    for name in sorted(report.get("vulnerabilities", {})):
        vuln = report["vulnerabilities"][name]
        severity = vuln.get("severity", "")
        line = "%s %s (%s)" % (name, severity, vuln.get("range", ""))
        if not prod or severity not in BLOCKING_NPM:
            informational.append(line)
        elif ("npm", name, "") in accepted:
            accepted_hits.append(line)
        else:
            blocking.append(line)
    return blocking, accepted_hits, informational


def stale(accepted, ecosystem, seen):
    return ["%s %s %s: accepted but no longer reported; remove it" % (ecosystem, key[1], key[2])
            for key in sorted(accepted) if key[0] == ecosystem and key[1:] not in seen]


def run(command, cwd):
    try:
        return subprocess.run(command, cwd=cwd, capture_output=True, text=True, timeout=900)
    except (OSError, subprocess.TimeoutExpired) as error:
        raise GateError("vuln_source_unavailable: " + type(error).__name__) from None


def scan_go(go):
    proc = run([go, "-C", "tools/vulncheck", "tool", "govulncheck", "-C", str(ROOT), "-format", "json", "./..."], ROOT)
    if proc.returncode != 0:
        tail = (proc.stderr.strip().splitlines() or ["no output"])[-1]
        raise GateError("vuln_source_unavailable: govulncheck exited %d: %s" % (proc.returncode, tail[:200]))
    return go_findings(decode_stream(proc.stdout))


def scan_npm(npm, prod):
    command = [npm, "audit", "--json"] + (["--omit=dev"] if prod else [])
    proc = run(command, ROOT)
    try:
        report = json.loads(proc.stdout)
    except ValueError:
        raise GateError("vuln_source_unavailable: npm audit printed no report") from None
    if "error" in report:
        raise GateError("vuln_source_unavailable: npm audit " + str(report["error"].get("code", "error")))
    return report


def print_section(title, lines):
    if lines:
        print(title)
        for line in lines:
            print("  " + line)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("ecosystem", choices=("go", "npm", "all"))
    parser.add_argument("--go", default=str(ROOT / ".bin/go"))
    parser.add_argument("--npm", default=str(ROOT / ".bin/npm"))
    parser.add_argument("--accepted", default=str(ACCEPTED))
    parser.add_argument("--today", default=os.environ.get("JELEE_VULN_TODAY"))
    args = parser.parse_args(argv)
    today = datetime.date.fromisoformat(args.today) if args.today else datetime.date.today()
    try:
        accepted, problems = load_accepted(args.accepted, today)
        failures = list(problems)
        if args.ecosystem in ("go", "all"):
            findings = scan_go(args.go)
            blocking, hits, info = evaluate_go(findings, accepted)
            print("go: %d called, %d accepted, %d not called" % (len(blocking) + len(hits), len(hits), len(info)))
            print_section("go: called and not accepted (blocking):", blocking)
            print_section("go: called, accepted until a fix lands:", hits)
            print_section("go: present but never called (report only):", info)
            failures += blocking
            for line in stale(accepted, "go", {(k, m) for k, v in findings.items() for m in v["reachable"]}):
                print("warning: " + line)
        if args.ecosystem in ("npm", "all"):
            prod = scan_npm(args.npm, True)
            blocking, hits, info = evaluate_npm(prod, accepted, True)
            dev = scan_npm(args.npm, False)
            prod_names = set(prod.get("vulnerabilities", {}))
            _, _, dev_info = evaluate_npm({"vulnerabilities": {k: v for k, v in dev.get("vulnerabilities", {}).items()
                                                               if k not in prod_names}}, accepted, False)
            print("npm: %d production high/critical, %d accepted, %d report only" % (
                len(blocking) + len(hits), len(hits), len(info) + len(dev_info)))
            print_section("npm: production, not accepted (blocking):", blocking)
            print_section("npm: production, accepted until a fix lands:", hits)
            print_section("npm: below high or development only (report only):", info + dev_info)
            failures += blocking
            seen = {(k, "") for k, v in prod.get("vulnerabilities", {}).items() if v.get("severity") in BLOCKING_NPM}
            for line in stale(accepted, "npm", seen):
                print("warning: " + line)
    except GateError as error:
        print("vulngate: " + str(error), file=sys.stderr)
        return 2
    if failures:
        print("vulngate: %d blocking finding(s); upgrade the dependency or record a dated acceptance in %s"
              % (len(failures), os.path.relpath(args.accepted, ROOT)), file=sys.stderr)
        return 1
    print("vulngate: ok")
    return 0


if __name__ == "__main__":
    sys.exit(main())
