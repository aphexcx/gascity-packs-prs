"""The room approval ask must carry the facts the owner is deciding on."""
from pathlib import Path


def test_join_skill_names_the_owner_decision():
    text = (Path(__file__).resolve().parents[1] / "skills/google-chat/SKILL.md").read_text()
    section = text.split("## Accepting a room invitation", 1)[1].split("\n## ", 1)[0]
    for phrase in ("room's name", "name and address", "outside", "read", "unless", "yes", "direct message", "code", "24 hours", "no answer", "--request", "--yes"):
        assert phrase in section, phrase


def test_the_help_and_the_readme_say_that_accept_opens_a_first_direct_chat():
    """Google refused the join there, measured on 2026-12-30 with two accounts of one Workspace (dy-5yhhmr)."""
    pack = Path(__file__).resolve().parents[1]
    for name in ("commands/join/help.md", "README.md"):
        words = " ".join((pack / name).read_text().split())
        for phrase in (
            "does not open a person's first direct chat",
            "Can't create memberships in direct messages between human users or with an app.",
            "one press on Accept in Google Chat",
            "Before the press, check the person's address; for a person outside the organization, ask the owner and press only after a clear yes.",
            "google-chat skill, under \"A person's first direct chat\"",
            "By the answer above, Google would refuse that join too.",
        ):
            assert words.count(phrase) == 1, (name, phrase)
        for gone in ("UNPROVEN: that Google shows a new direct chat", "UNPROVEN: that a teammate's new direct chat", "A teammate's direct chat needs no code.",
                     "joins a direct chat with a person of this organization", "joins such a chat too", "or a teammate's direct chat as described below"):
            assert gone not in words, (name, gone)
