"""Regression tests for the company-room agent response contract."""

from pathlib import Path


FRAGMENT = (
    Path(__file__).resolve().parents[1]
    / "template-fragments"
    / "slack-v0.template.md"
)


def test_group_message_offers_new_message_first() -> None:
    prompt = " ".join(FRAGMENT.read_text(encoding="utf-8").lower().split())
    first = "start a new group message in slack with the same people and me in the to line."
    assert first in prompt
    assert prompt.index(first) < prompt.index("gc slack open-group")
    assert "move to private channel" not in prompt
    assert "convert" not in prompt
    assert "turn the group into a channel" not in prompt


def test_thread_ambient_response_gate_and_native_identity_contract() -> None:
    prompt = FRAGMENT.read_text(encoding="utf-8")
    normalized = " ".join(prompt.lower().split())

    assert "`thread_ambient`" in prompt
    assert "distinct case-insensitive word" in normalized
    assert "directly and strongly relevant or actionable" in normalized
    assert "otherwise, do not post" in normalized
    assert "slack already attributes every reply to your agent identity" in normalized
    assert "do not prefix the message with your name or handle" in normalized

    assert "always prefix your slack message" not in normalized
    assert "prefixed with your identity" not in normalized
    assert "single asterisks" not in normalized


def test_mention_only_standing_rules_and_explicit_reply_form() -> None:
    prompt = FRAGMENT.read_text(encoding="utf-8")
    normalized = " ".join(prompt.lower().split())

    assert "mention-only mode" in normalized
    assert "@mentions of your bot user" in normalized
    assert "messages addressed to your handle" in normalized
    assert "replies in threads you posted in" in normalized
    assert "gc slack read --conversation-id <channel>" in prompt
    assert (
        "gc slack publish-to-channel --conversation-id <channel> "
        "--thread-ts <thread_ts> --body-file <file>"
    ) in prompt
    assert "reply-current --thread-current" in prompt
    assert "upload --thread-current" in prompt
    assert "once gc has confirmed" in normalized
    assert "company-room pointer" in normalized


def test_mention_only_reaction_guidance_uses_shared_catalog() -> None:
    prompt = FRAGMENT.read_text(encoding="utf-8")
    section = prompt.split("### Mention-only rooms", 1)[1].split("## When to respond", 1)[0]
    normalized = " ".join(section.split())

    assert "matching reaction from the Reactions section" in normalized
    assert "writing_hand" not in section
    assert "`gc slack react`" not in section
    assert (
        "gc slack react --conversation-id <channel> "
        "--message-id <message_ts> --emoji <name>"
    ) in section


def test_reaction_vocabulary_contract() -> None:
    prompt = FRAGMENT.read_text(encoding="utf-8")
    normalized = " ".join(prompt.split())

    assert prompt.startswith('{{ define "slack-v0" -}}\n')
    assert prompt.endswith("{{- end }}\n")

    respond = prompt.index("## When to respond")
    reactions = prompt.index("## Reactions")
    reply = prompt.index("## How to reply")
    assert respond < reactions < reply

    section = prompt[reactions:reply]
    for name in ("eyes", "mag", "+1", "white_check_mark", "alarm_clock"):
        assert f"| `{name}` |" in section, name
    assert (
        "gc slack react --conversation-id Cxxx --message-id 1234.5678 --emoji NAME"
        in section
    )
    assert "--session SID" not in section
    assert "latest message routed to your session" not in section
    assert (
        "Take both values from the reminder of the message you are answering: "
        "the channel id, and that message's own timestamp (`origin_ts`, "
        "`Slack ts`, `Message id` or `ts=`), never its thread root. In a batch "
        "of several messages, a message's own timestamp is the one in brackets "
        "at the start of its line; `Message id` names only the newest. Never "
        "react without both values, even where a reminder prints a react "
        "command that leaves them out: the command then reacts to the latest "
        "message it can find for your session, which may be another one, and "
        "it never finds a "
        "company turn (a company room, DM or group DM). Its receipt can still "
        "say delivered. When the reminder does not show both values, do not "
        "react: say the same thing in words."
    ) in " ".join(section.split())

    assert (
        "a message to you that only confirms, thanks, agrees or closes a topic "
        "gets the reaction from the first table that fits it as the whole "
        "answer. No text follows it."
    ) in normalized
    assert (
        "On an `ambient` or `thread_ambient` turn, the rules under When to respond "
        "still decide whether you answer at all, with a reaction or in words."
    ) in normalized
