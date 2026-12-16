#!/usr/bin/env python3
"""Check rendering, rejection of bad settings and optionally nft syntax."""

from pathlib import Path
import subprocess
import sys
import unittest


ROOT = Path(__file__).resolve().parent
CHECK = "--check" in sys.argv
BASE = ["--interface", "eth0", "--port", "443"]


def render(*args, expected=0):
    command = [sys.executable, ROOT / "render-edge.py", *args]
    if CHECK:
        command.append("--check")
    result = subprocess.run(command, capture_output=True, text=True, check=False)
    if result.returncode != expected:
        raise AssertionError(f"{command} returned {result.returncode}: {result.stderr}")
    return result.stdout


class EdgeRules(unittest.TestCase):
    def test_dual_stack(self):
        rules = render(*BASE, "--port", "8443", "--interface", "enp1s0",
                       "--ipv4", "192.0.2.1", "--ipv4", "192.0.2.2", "--ipv6", "2001:db8::1",
                       "--source-rate", "7", "--global-rate", "90",
                       "--source-connections", "13", "--global-connections", "57")
        self.assertEqual(rules.count('iifname { "eth0", "enp1s0" }'), 4)
        self.assertEqual(rules.count("tcp dport { 443, 8443 }"), 4)
        self.assertEqual(rules.count("ip daddr { 192.0.2.1, 192.0.2.2 }"), 2)
        self.assertEqual(rules.count("ip6 daddr { 2001:db8::1 }"), 2)
        self.assertEqual(rules.count("limit rate 7/second burst 14"), 2)
        self.assertIn("limit rate over 90/second burst 180", rules)
        self.assertEqual(rules.count("ct count 13"), 2)
        self.assertIn("ct count over 57", rules)
        self.assertNotIn("$", rules)
        self.assertNotIn("flush ruleset", rules)

    def test_single_stack(self):
        ipv4 = render(*BASE, "--ipv4", "192.0.2.10")
        ipv6 = render(*BASE, "--ipv6", "2001:db8::10")
        self.assertNotIn("ip6 daddr", ipv4)
        self.assertNotIn("ip daddr", ipv6)
        for rules in [ipv4, ipv6]:
            self.assertEqual(rules.count("jump gateway_syn"), 1)
            self.assertEqual(rules.count("jump connections"), 1)

    def test_invalid_settings(self):
        for option in [[], ["--ipv4", "::1"], ["--ipv6", "127.0.0.1"],
                       ["--ipv4", "0.0.0.0"], ["--ipv6", "fe80::1%eth0"],
                       ["--ipv4", "192.0.2.1/24"]]:
            self.assertEqual(render(*BASE, *option, expected=2), "")
        for key, value in [("--interface", "lo"), ("--interface", 'eth0";'),
                           ("--port", "0"), ("--port", "65536"),
                           ("--source-rate", "257"), ("--global-connections", "1")]:
            self.assertEqual(render(*BASE, "--ipv4", "192.0.2.1", key, value, expected=2), "")

    @unittest.skipUnless(CHECK, "pass --check to run nft --check")
    def test_native_egress(self):
        rules = (ROOT / "gateway-egress.nft").read_text(encoding="utf-8")
        # Package accounts are absent on the test runner.
        rules = rules.replace('skuid "devbox-kvm"', 'skuid "root"')
        subprocess.run(["nft", "--check", "--file", "-"], input=rules, text=True, check=True)


if __name__ == "__main__":
    if CHECK:
        sys.argv.remove("--check")
    unittest.main()
