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

    def test_skill_names_the_sign_and_the_way_through_a_waiting_direct_chat(self):
        text = (Path(__file__).resolve().parents[1] / "skills/google-chat/SKILL.md").read_text()
        reply = text.split("## How to reply", 1)[1].split("\n## ", 1)[0]
        lines = [" ".join(line.split()) for line in reply.split("\n- ")]
        sign = next(line for line in lines if line.startswith("**A new direct chat that answers `auth`"))
        for phrase in ("an answer or a reaction", "`join` with `not_available` or a 403", "not a broken sign-in", "waits for your Accept"):
            self.assertIn(phrase, sign)
        way = next(line for line in lines if line.startswith("**The way through:**"))
        for phrase in (
            "chat.google.com in your own browser, signed in as yourself",
            "check the person's address and not only the name",
            "press Accept once",
            "answer with a new message",
            "A colleague needs no owner's yes; a room or a person outside your organization does.",
        ):
            self.assertIn(phrase, way)


if __name__ == "__main__":
    unittest.main()
