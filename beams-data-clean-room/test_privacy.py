# Tests for the privacy rules and the sample's expected results. Run from this
# folder, with Flask installed:  python3 test_privacy.py
import copy
import json
import os
import subprocess
import sys
import tempfile
import unittest

sys.dont_write_bytecode = True   # keep __pycache__ out of the repo folder
import app  # noqa: E402

HERE = os.path.dirname(os.path.abspath(__file__))

# What the sample data should show at 2026-10-01 (the README table).
EXPECTED = {
    "Engineering": {"red": {"R2", "C2"}, "suppressed": {"R1", "R4", "C4"}},
    "Product": {"red": {"M1", "M2", "M3"}, "suppressed": {"R1", "R2", "R4", "P2", "P3", "C3"}},
    "Sales": {"red": {"R3", "C3"}, "suppressed": {"R1", "R2", "R4", "M3", "C2"}},
    "Marketing": {"red": {"P1", "P2"}, "suppressed": {"R1", "R2", "R4", "M3", "P3", "C3"}},
    "G&A": {"red": set(), "suppressed": {"R1", "R2", "R4", "M3", "P3", "C3"}},
}
COMPANY_HIDDEN = {"R2", "P2", "C2", "C4"}


def with_status(block, status):
    return {k for k, v in block.items() if isinstance(v, dict) and v["status"] == status}


class SampleAndGateTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        out = os.path.join(tempfile.mkdtemp(), "metrics.json")
        subprocess.run([sys.executable, os.path.join(HERE, "worker", "compute_metrics.py"),
                        os.path.join(HERE, "data", "people_coded.csv"), out, "2026-10-01"], check=True)
        with open(out) as f:
            cls.raw = json.load(f)

    def test_sample_gives_expected_table(self):
        got = {org: {"red": with_status(b, "red"), "suppressed": with_status(b, "suppressed")}
               for org, b in self.raw["orgs"].items()}
        self.assertEqual(got, EXPECTED)
        self.assertEqual(with_status(self.raw["company"], "suppressed"), COMPANY_HIDDEN)

    def test_gate_passes_sample_and_drops_n(self):
        metrics, reasons = app.clean_metrics(copy.deepcopy(self.raw))
        self.assertEqual(reasons, [])
        blocks = [metrics["company"], *metrics["orgs"].values()]
        self.assertFalse(any("n" in m for b in blocks for m in b.values() if isinstance(m, dict)))

    def test_gate_blocks_small_n(self):
        raw = copy.deepcopy(self.raw)
        raw["orgs"]["Sales"]["C1"]["n"] = 3
        self.assertTrue(app.clean_metrics(raw)[1])

    def test_gate_blocks_subtraction(self):
        # Company n minus the visible orgs' n would leave 3 people.
        raw = copy.deepcopy(self.raw)
        raw["company"]["C1"]["n"] = sum(raw["orgs"][o]["C1"]["n"] for o in app.ORGS) + 3
        self.assertTrue(any("reveals" in r for r in app.clean_metrics(raw)[1]))

    def test_text_gate(self):
        for text in ["Two engineers left.", "3 in Sales left this year.", "Two from G&A quit.",
                     "3 with low ratings left.", "Two in R&D's platform group quit.", "1-2 direct reports quit.", "３ engineers left.",
                     "Pay for emp_56121ed67d is low.", "Salary $215,000.", "A team of 3 managers.",
                     "2/9 new reps quit.", "Write to jo@example.com."]:
            self.assertTrue(app.gate_text(text), text)
        for text in ["Regretted attrition is 57.1% (red).",
                     "Managers with 1 or 2 direct reports are 40% of managers.",
                     "Hold 1 on 1s with recently promoted managers.",
                     "First-year attrition in Sales is high; review onboarding."]:
            self.assertEqual(app.gate_text(text), [], text)


if __name__ == "__main__":
    unittest.main()
