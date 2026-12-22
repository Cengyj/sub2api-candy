"""Refuse false comparisons, while still reporting different consumption under a fixed cap."""
from copy import deepcopy
import unittest
from unittest.mock import patch

if __package__:
    from . import test_proof, lab, resources
    with patch.dict("sys.modules", lab=lab, proof=test_proof.proof, resources=resources):
        from . import compare
else:
    import compare
    import test_proof


class ComparisonTest(unittest.TestCase):
    def setUp(self):
        self.old = test_proof.proof.analyze(test_proof.fixture())
        self.old.update(images=dict(mock="p", app="old", postgres="pg", redis="r"),
                        sha256="x", limits=dict(app=[1,512]), harness=dict(mock="a"))
        self.new = deepcopy(self.old)
        self.new["images"]["app"] = "new"
        self.new["options"]["image"] = "new"
        self.new["sha256"] = "y"

    def test_equal_caps_and_actual_usage(self):
        self.assertTrue(compare.comparable(self.old, self.new))
        self.new["calls"] -= 1
        self.assertFalse(compare.comparable(self.old, self.new))
        self.new["calls"] += 1
        self.new["reported_tokens"] -= 1
        self.assertFalse(compare.comparable(self.old, self.new))

    def test_refuse_different_conditions_or_duplicated_data(self):
        for section, key in (("options", "rps"), ("options", "interval"), ("options", "check_ms"),
                             ("options", "concurrency"), ("options", "script"), ("harness", "mock"),
                             ("images", "postgres"), ("limits", "app"), ("business", "all_requests")):
            with self.subTest(section=section, key=key):
                other = deepcopy(self.new)
                other[section][key] = "changed"
                with self.assertRaises(RuntimeError):
                    compare.comparable(self.old, other)
        with self.assertRaises(RuntimeError):
            compare.comparable(self.old, self.old)
        self.old["harness"] = self.new["harness"] = None
        with self.assertRaises(RuntimeError):
            compare.comparable(self.old, self.new)
