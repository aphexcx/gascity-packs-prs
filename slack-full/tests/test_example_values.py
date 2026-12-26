"""The files that ship show made-up values only."""
from pathlib import Path
import re
import sys

PACK = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(PACK / "scripts"))
from slack_mrkdwn import escape_accidental_mrkdwn  # noqa: E402

SHIPPED = [path for folder in ("scripts", "commands", "template-fragments", "docs")
           for path in sorted((PACK / folder).rglob("*"))
           if path.suffix in (".py", ".sh", ".md", ".toml")]
SHIPPED += [PACK / "README.md", PACK / "adapter/SETUP.md", PACK / "manifest/README.md"]

SLACK_ID = re.compile(r"\b[ABCDGSTUW]0[A-Z0-9]{6,11}\b")
# U0EXAMPLE1, C0123ROOM01 or one character four times over, as in T0XXXXXXXXX.
MADE_UP = re.compile(r"EXAMPLE|0123|OLLIEAPP|([A-Z0-9])\1{3}")

# "approximately" written with a tilde, twice in one line: Slack strikes out
# everything between the two.
TILDE_EXAMPLE = "~$40.5k … ~$12.5k"


def test_every_slack_id_in_a_shipped_file_looks_made_up():
    found = [(str(path.relative_to(PACK)), match) for path in SHIPPED
             for match in SLACK_ID.findall(path.read_text(encoding="utf-8"))]
    assert found  # the pattern still finds the examples
    odd = [hit for hit in found if not MADE_UP.search(hit[1])]
    assert not odd, f"write an example id as U0EXAMPLE1 or C0XXXXXXXXX: {odd}"


def test_the_prompt_shows_the_tilde_example_of_the_help_pages():
    prompt = (PACK / "template-fragments/slack-v0.template.md").read_text(encoding="utf-8")
    help_page = (PACK / "commands/publish/help.md").read_text(encoding="utf-8")
    assert f'"{TILDE_EXAMPLE}"' in prompt
    assert f'"{TILDE_EXAMPLE}"' in help_page
    # The example is one that the guard has to change, or it would show nothing.
    assert "~" not in escape_accidental_mrkdwn(TILDE_EXAMPLE)
