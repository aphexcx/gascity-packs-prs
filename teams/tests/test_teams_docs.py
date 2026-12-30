"""The teams pack's skill, README and files say only what the pack does and hold no identity."""
import hashlib
import re
import subprocess
import unittest
from pathlib import Path


PACK = Path(__file__).resolve().parents[1]
SKILL = PACK / "skills/teams/SKILL.md"
README = PACK / "README.md"
GRAPH_RULE = ("> It's a violation of the terms of use to use Microsoft Teams as a log file. "
              "Only send messages that people will read.")
GUID = re.compile(r"\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b")


def pack_files():
    """Every file of the pack Git would ship: tracked plus untracked, ignored left out.

    Python's own caches are left out too, even where no ignore file covers them:
    a .pyc records its source's absolute path.
    """
    out = subprocess.check_output(["git", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", "."],
                                  cwd=PACK)
    paths = [PACK / p for p in out.decode().split("\0") if p]
    return [p for p in paths if p.is_file() and "__pycache__" not in p.parts and p.suffix != ".pyc"]


def verbs():
    return {c.parent.name for c in (PACK / "commands").glob("*/command.toml")}


class SkillTest(unittest.TestCase):
    def setUp(self):
        self.text = SKILL.read_text()

    def test_frontmatter_names_the_skill(self):
        head = re.match(r"^---\nname: teams\ndescription: (.+)\n---\n", self.text)
        self.assertIsNotNone(head, "missing frontmatter")
        self.assertIn("Teams", head[1])

    def test_frontmatter_values_are_yaml_safe(self):
        # A bare ": " in an unquoted one-line value makes a strict YAML parser
        # read a nested mapping ("mapping values are not allowed"), and a
        # YAML-based skill loader then drops the skill. The same check as
        # contributing-to-gascity/tests/test_contributing_skill_frontmatter.py.
        # A quoted value carries no escape either: gc's own reader strips one
        # pair of quotes and reads no escapes, so both read the same words.
        body = re.match(r"\A---\n(?P<body>.*?)\n---\n", self.text, re.S)["body"]
        for line in body.splitlines():
            m = re.match(r"^(?P<key>[A-Za-z][\w-]*):[ \t](?P<value>\S.*)$", line)
            if not m:
                continue
            key, value = m["key"], m["value"]
            if value[0] in "\"'":
                self.assertEqual(value[-1], value[0], f"front matter '{key}' opens a quote it does not close")
                self.assertNotRegex(value[1:-1], r"[\\" + value[0] + "]",
                                    f"front matter '{key}' has an escape inside its quotes")
            elif value[0] not in "|>[{":
                self.assertNotIn(": ", value, f"front matter '{key}' has an unquoted ': ': quote the value")

    def test_graphs_rule_is_quoted_verbatim(self):
        self.assertIn(GRAPH_RULE + "\n", self.text)

    def test_only_existing_verbs_are_named(self):
        named = set(re.findall(r"gc teams ([a-z][\w-]*)", self.text))
        self.assertTrue(named, "the skill names no verb")
        self.assertLessEqual(named, verbs(), f"verbs that do not exist: {named - verbs()}")

    def test_when_to_write_and_what_to_say_if_asked(self):
        text = " ".join(self.text.split())
        for phrase in ("gc teams reply-current --to", "gc teams publish --conversation-id",
                       "When unsure, stay silent.", "something specific", "every message",
                       "asked directly", "say you are an AI", "Never claim to be a person",
                       "Do not add an AI line"):
            self.assertIn(phrase, text)

    def test_distinguishes_uncertain_delivery_from_a_definite_refusal(self):
        text = " ".join(self.text.split())
        self.assertIn("Never use a fresh key to retry an uncertain send", text)
        self.assertIn("definite refusal", text)
        self.assertIn("new key", text)

    def test_a_chat_is_started_only_on_the_owners_word(self):
        text = " ".join(self.text.split())
        for phrase in ("only when your owner told you to", "Never add an outsider on your own judgment",
                       "The first line of your first message says who writes",
                       "Never start a group again with a new key until",
                       "Microsoft offers the box no look-up by mail address"):
            self.assertIn(phrase, text)

    def test_every_refusal_code_the_skill_names_is_explained_by_the_adapter(self):
        source = (PACK / "adapter/internal/keyholder/keyholder.go").read_text()
        for code in re.findall(r"^- `([a-z_]+)`:", self.text, re.M):
            self.assertIn(f'case "{code}"', source)


class ReadmeTest(unittest.TestCase):
    def setUp(self):
        self.text = README.read_text()

    def section(self, title):
        match = re.search(rf"^## {re.escape(title)}\n(.*?)(?=^## |\Z)", self.text, re.M | re.S)
        self.assertIsNotNone(match, f"missing section {title}")
        return match[1]

    def test_names_every_verb_and_the_doctor_row(self):
        for verb in verbs():
            self.assertIn(f"gc teams {verb}", self.text)
        self.assertIn("`teams` row", self.text)

    def test_the_admins_list_has_five_steps(self):
        self.assertEqual(len(re.findall(r"^\d\. ", self.section("What the customer's admin does"), re.M)), 5)

    def test_outbound_and_the_ai_rule_are_settled(self):
        questions = self.section("Open questions that bear on a customer")
        self.assertEqual(len(re.findall(r"^- ", questions, re.M)), 4)
        self.assertNotIn("AI", questions)
        self.assertNotIn("Outbound", self.section("Not built yet"))
        for phrase in ("gc teams reply-current", "gc teams publish", "asked directly",
                       "never claims to be a person", "no automatic AI line"):
            self.assertIn(phrase, " ".join(self.text.split()))

    def test_the_app_registration_is_configuration(self):
        text = self.section("The app registration is configuration")
        self.assertIn("This pack holds no client id, tenant id or app name", text)

    def test_every_code_the_adapter_explains_is_in_the_table(self):
        source = (PACK / "adapter/internal/keyholder/keyholder.go").read_text()
        for code in re.findall(r'case "([a-z_]+)"', source):
            self.assertIn(f"| `{code}` |", self.section("The key holder"))


class SecondKeyTest(unittest.TestCase):
    """A box that gets a second key of the ingress: the order, and what the pages promise."""

    def setUp(self):
        manual = (PACK / "gateway/README.md").read_text()
        match = re.search(r"^- \*\*A second key\*\*.*?(?=^- \*\*)", manual, re.M | re.S)
        self.assertIsNotNone(match, "the manual has no second key")
        self.steps = [" ".join(s.split()) for s in re.findall(r"^  \d\. (.*?)(?=^  \d\. |^$)", match[0], re.M | re.S)]
        self.manual = " ".join(match[0].split())
        self.operator = " ".join((PACK / "ops/teams-code.md").read_text().split())
        self.leaked = " ".join(manual[manual.index("- **A leaked address.**"):].split("\n## ")[0].split())

    def test_the_order_begins_with_what_still_waits(self):
        self.assertEqual(len(self.steps), 4, self.steps)
        for step, phrases in zip(self.steps, (
                ("`gc teams status`", "`enrolled` without `retrying`", "`held 0`", "`0 waiting at gc`",
                 "`0 chats behind a draft`", "Until then wait, or tell the owner what will be missing", "in its newest form alone"),
                ("End the old enrolment by its id",),
                ("delete the file that `TEAMS_GATEWAY_CREDENTIAL` names", "Wait two minutes"),
                ("`teams-code.py enrol`",))):
            for phrase in phrases:
                self.assertIn(phrase, step)
        self.assertIn("For a leaked address the key ends at once, and an edit in between may be lost", self.manual)
        self.assertIn("from step 2", self.leaked)

    def test_the_operators_page_has_the_same_order(self):
        order = self.operator[self.operator.index("**A box gets a second key in this order:**"):]
        at = [order.index(words) for words in ("wait until `gc teams status`", "end its old enrolment by the id", "delete the old key file",
                                               "wait two minutes", "then `enrol`")]
        self.assertEqual(at, sorted(at))

    def test_both_pages_say_what_can_still_be_lost(self):
        minute = "Even when all three are zero, a message that is edited in the minute before the old key ends may arrive in its newest form alone."
        self.assertIn(minute, self.steps[0])
        self.assertIn(minute, self.operator)
        self.assertIn("Without that file nothing from before is read: the box begins with what is written after its new start.", self.manual)

    def test_the_status_shows_the_counts_that_the_order_names(self):
        status = (PACK / "commands/status.sh").read_text()
        for words in ('Inbound: enrolled\\(if .retrying then ", retrying"', "held \\(.held)",
                      "\\(.waiting // 0) waiting at gc", "\\(.kept // 0) chats behind a draft"):
            self.assertIn(words, status)

    def test_other_pages_point_at_the_right_step(self):
        rows = {row.split("|")[1].strip(): row for row in (PACK / "ops/teams-code.md").read_text().splitlines()
                if '"A second key", from step' in row}
        self.assertEqual({words: re.search(r"from step (\d)", row)[1] for words, row in rows.items()},
                         {'"holds a key to a Teams gateway already"': "3", '"is enrolled already"': "2"})
        self.assertIn("needs five minutes in step 3", self.manual)

    def test_both_time_promises_name_their_condition(self):
        for phrase in ("When the reader rests, that begins within a minute. A long read of the chats ends first.",
                       "A box that was just updated from an older adapter moves at its next renewal, at most half an hour later, "
                       "unless Microsoft has asked the box to wait."):
            self.assertIn(phrase, self.manual)
        readme = " ".join(README.read_text().split())
        for phrase in ("When the reader rests, it sees within half a minute that the key file went or changed. "
                       "A long read of the chats ends first.",
                       "A file from an older version has no such note. The next renewal, at most half an hour later unless Microsoft has "
                       "asked the box to wait, then compares"):
            self.assertIn(phrase, readme)
        self.assertIn("within half an hour unless Microsoft has asked the box to wait.", " ".join((PACK / "CHANGELOG.md").read_text().split()))


class HygieneTest(unittest.TestCase):
    def test_no_guid_except_published_graph_examples(self):
        publisher = "0bf30f3b-4a52-48df-9a82-234910c4a086"
        # Apart from Graph's public notification service, allow exactly the
        # known values of each fixture, documented in the SOURCES.md beside it.
        # The adapter's Graph examples are listed in fakegraph/examples/SOURCES.md.
        graph = "adapter/internal/fakes/fakegraph/examples/"
        jacob = "57508269b9738999c6eb53b86aa175750a228e219807ada8dcdbeff2784e5c81"
        outsider = {"693078c7b6b80a654979afb22c13de551abf4b53559e04f7693b089c507dcb8f",
                    "a0fb2faaa6e7000e06555f9b1412c93b6418808e9abc3349de792bc0dbd3391b"}
        examples = {
            "gateway/test/fixtures/chat-message-created.json": {"be41d4b0e8043b46e815ad7ded852fcc73c0d3da84d285560f97ed2ec86d064a"},
            "gateway/test/fixtures/message-basic.json": {"459315c94bf6dc280ba1e3d7b035ddc0797f0ec4ccf285f408733ee8b21dad40"},
            graph + "add-member.request.json": {jacob},
            graph + "add-outsider.request.json": outsider,
            graph + "start-one-to-one-with-outsider.request.json": {jacob, *outsider},
            graph + "start-group.request.json": {"362a88fd63fe147c4fa440a09089467bf366c3277b3c5e08a11ba0d19efe7c97",
                                                 "8178b91225c999f6667d22d0420ac130d196b3862f450c4ee153718ec20dc6d4",
                                                 "bd05b964c9efa9ee7159d762840331d67acc010f9fcad1d08e18c0d6ec238878"},
            graph + "members.response.json": {"37e4914d764d99601a40cee437962ab183bf9439636a626af822eae5b73da2c7",
                                              "604bdbd866cff465ba0fe9a540b0d1838a744b622f31e6d1a7f8c04617fd0567"},
        }
        found = []
        for path in pack_files():
            name = path.relative_to(PACK).as_posix()
            matches = [m for m in GUID.findall(path.read_text(errors="replace")) if m != publisher]
            if matches and {hashlib.sha256(m.encode()).hexdigest() for m in matches} == examples.get(name):
                continue
            if matches:
                found.append(name)
        self.assertEqual(found, [], "a client id, tenant id or other GUID is in the pack")

    def test_the_adapter_never_names_a_refresh_token_or_secret(self):
        for path in pack_files():
            self.assertNotRegex(path.read_text(errors="replace"),
                                r"-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----", str(path.relative_to(PACK)))
        for source in (PACK / "adapter").rglob("*.go"):
            if source.name.endswith("_test.go"):
                continue
            text = source.read_text().lower()
            for word in ("refresh_token", "refreshtoken", "client_secret", "offline_access\""):
                self.assertNotIn(word, text, f"{source.relative_to(PACK)} names {word}")

    def test_no_home_path_in_the_pack(self):
        this = Path(__file__).resolve()
        found = [str(p.relative_to(PACK)) for p in pack_files()
                 if p.resolve() != this and re.search(r"/Users/|/home/[a-z]", p.read_text(errors="replace"))]
        self.assertEqual(found, [])

    def test_only_pinned_reader_dependencies(self):
        mod = (PACK / "adapter/go.mod").read_text()
        sums = (PACK / "adapter/go.sum").read_text()
        deps = re.findall(r"^\s*(\S+) (v\S+)", mod, re.M)
        self.assertEqual({name for name, _ in deps}, {
            "github.com/coder/websocket", "github.com/golang-jwt/jwt/v5",
            "golang.org/x/net", "golang.org/x/sys"})
        for name, version in deps:
            self.assertRegex(version, r"^v\d+\.\d+\.\d+$")
            self.assertIn(f"{name} {version} h1:", sums)


if __name__ == "__main__":
    unittest.main()
