"""The skill text must explain where to find Google's refusal reason and what a 403 in a joined readable chat means."""
from pathlib import Path
import unittest


class RefusalSkillTest(unittest.TestCase):
    def test_skill_explains_google_refusal_fields_and_403_meaning(self):
        text = (Path(__file__).resolve().parents[1] / "skills/google-chat/SKILL.md").read_text()
        words = " ".join(text.split())
        for phrase in (
            "google_http_status",
            "google_status",
            "google_reason",
            "failure_kind",
            "stderr",
            "403",
            "joined and readable",
            "not a sign-in fault",
            "scope",
            "configuration",
        ):
            self.assertIn(phrase, words)
        self.assertNotIn("google_message", words)


if __name__ == "__main__":
    unittest.main()
