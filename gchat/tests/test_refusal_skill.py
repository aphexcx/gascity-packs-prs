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

    def test_a_first_direct_chat_has_its_own_section_before_the_rooms(self):
        """An assistant that looks under "Accepting" met the join first, and its --check sent it to ask for a permission."""
        text = (Path(__file__).resolve().parents[1] / "skills/google-chat/SKILL.md").read_text()
        head = "## A person's first direct chat"
        self.assertEqual(text.count(head + "\n"), 1)
        before, after = text.split(head + "\n", 1)
        self.assertNotIn("gc gchat join", before)
        section, rest = after.split("\n## ", 1)
        self.assertTrue(rest.startswith("Accepting a room invitation\n"))
        words = " ".join(section.split())
        for phrase in (
            "waits for your Accept",
            "their messages reach you, but every answer and reaction fails with `auth` or a 403",
            "Your sign-in is not broken",
            "`gc gchat join` does not open it, whatever permission this box has",
            "`--check` only says whether this box has the join permission; it looks at no chat",
            "chat.google.com in your own browser, signed in as yourself",
            "Check the person's address, not only the name",
            "A colleague needs no owner's yes",
            "For a person outside your organization, ask the owner and accept only after a clear yes. No answer or a no: leave the request waiting.",
            "Press Accept once",
            "answer with a new message",
        ):
            self.assertIn(phrase, words)

    def test_the_rest_of_the_skill_says_it_no_second_time(self):
        text = (Path(__file__).resolve().parents[1] / "skills/google-chat/SKILL.md").read_text()
        words = " ".join(text.split())
        for once in ("press Accept", "chat.google.com", "waits for your Accept"):
            self.assertEqual(words.lower().count(once.lower()), 1, once)
        for gone in ("with no other flag first", "no_code_needed", "same Workspace domain id"):
            self.assertNotIn(gone, words)
        rooms = text.split("## Accepting a room invitation", 1)[1].split("\n## ", 1)[0]
        self.assertNotIn("A direct chat with a person of your own organization", rooms)
        reply = text.split("## How to reply", 1)[1].split("\n## ", 1)[0]
        self.assertIn("see \"A person's first direct chat\"", " ".join(reply.split()))


if __name__ == "__main__":
    unittest.main()
