"""The skill text must explain where to find Google's refusal reason and what a 403 in a joined readable chat means."""
from pathlib import Path
import unittest


class RefusalSkillTest(unittest.TestCase):
    def test_skill_explains_google_refusal_fields_and_403_meaning(self):
        text = (Path(__file__).resolve().parents[1] / "skills/google-chat/SKILL.md").read_text()
        refusal = next(
            paragraph for paragraph in text.split("\n\n")
            if "google_http_status" in paragraph
        )
        words = " ".join(refusal.split())
        for phrase in (
            "google_http_status",
            "google_status",
            "google_reason",
            "failure_kind",
            "stderr on failed reactions",
            "403",
            "joined and readable",
            "not a sign-in fault",
            "scope",
            "configuration",
        ):
            self.assertIn(phrase, words)
        self.assertNotIn("google_message", text)


if __name__ == "__main__":
    unittest.main()
