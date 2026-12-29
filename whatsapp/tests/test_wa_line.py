"""whatsapp/ops/wa-line.py, every act against the stand-ins of wa_line_world.py. Every key is made up."""
from datetime import datetime, timedelta, timezone
import importlib.util
import json
import re
import shlex
import stat

import pytest

from wa_line_world import CREDENTIAL, KEYS, PROGRAM, World, make_repo

KEY_FILES = {"cloudflare/api-token", "whatsapp/META_APP_SECRET"}
SECRETS = {"META_APP_SECRET", "META_VERIFY_TOKEN", "ADMIN_TOKEN", "WRAP_KEY"}
HELD = r"POST /v1/admin/door"


@pytest.fixture(scope="module")
def repo(tmp_path_factory):
    return make_repo(tmp_path_factory.mktemp("repo"))


@pytest.fixture
def world(tmp_path, repo):
    world = World(tmp_path, repo)
    yield world
    world.close()


def day(ago=0):
    return (datetime.now(timezone.utc) - timedelta(days=ago)).strftime("%Y-%m-%d")


def make(world, box="boxone0001", commit=0, name="Padaria São João", **more):
    done = world.run("make", "--box", box, "--contact", "The Owner", "--name", name, "--commit", world.commits[commit], **more)
    assert done.returncode == 0, done.all
    return re.search(r"wa-[a-z0-9]{8}", done.stdout)[0]


def mark(world, line, ago=0):
    done = world.run("mark", line, "--by", "A Person", "--day", day(ago), "--how", "plan")
    assert done.returncode == 0, done.all


def no_key_in(world, *texts):
    for text in texts:
        for key in world.secrets():
            assert key not in text


def standing(world):
    """What there is of the lines, at Cloudflare and in the vault, by the line's name."""
    return {*world.gateways, *world.stores, *(host.removesuffix(".lines.example") for host in world.addresses)} | {
        "wa-" + x.split("_")[1].lower() for x in world.vault}


# -- making ---------------------------------------------------------------------------------------


def test_make_sets_up_one_gateway_with_a_store_and_keys_of_its_own(world):
    line = make(world)
    row = world.lines()["lines"][line]
    gateway = world.gateways[line]
    config = gateway["config"]
    assert row["state"] == "standing" and row["box"] == "boxone0001" and row["contact"] == "The Owner"
    assert row["address"] == f"https://{line}.lines.example"
    assert row["account"] is row["joined"] is row["mark"] is None
    assert config["name"] == line and config["workers_dev"] is config["preview_urls"] is False
    assert config["routes"] == [{"pattern": f"{line}.lines.example", "custom_domain": True}]
    assert config["d1_databases"][0]["database_id"] == world.stores[line]
    assert config["vars"]["LINE_MODE"] == "clients" and config["vars"]["LINE_COMMIT"] == world.commits[0]
    assert config["vars"]["PUBLIC_URL"] == row["address"]
    # One timed job, the look at Meta. What the gateway's own file says of its wake and its logs goes along.
    assert config["triggers"] == {"crons": ["2,17,32,47 * * * *"]} and config["durable_objects"] and config["observability"]["logs"]["invocation_logs"] is False
    assert set(gateway["secrets"]) == SECRETS and gateway["secrets"]["META_APP_SECRET"] == KEYS["app"]
    assert list(world.vault.values()) == [gateway["secrets"]["ADMIN_TOKEN"]]
    assert gateway["door"]["state"] == "closed"
    assert [row["argv"][0] for row in world.tools("wrangler")] == ["d1", "deploy"]


def test_two_lines_share_no_key_and_no_store(world):
    one, two = make(world), make(world, "boxtwo0002")
    first, second = (world.gateways[line]["secrets"] for line in (one, two))
    for key in SECRETS - {"META_APP_SECRET"}:
        assert first[key] != second[key] and len(first[key]) >= 43
    assert len(set(first.values())) == 4 and len(set(world.stores.values())) == 2


def test_the_address_holds_nothing_the_caller_typed(world):
    line = make(world, name="Famous Bakery")
    assert "amous" not in json.dumps([world.lines()["lines"][line]["address"], world.gateways, world.stores, list(world.vault)])


def test_keys_go_only_where_they_belong(world):
    done = world.run("make", "--box", "boxzero000", "--contact", "c", "--name", "A Business", "--commit", world.commits[0])
    assert done.opened == KEY_FILES
    no_key_in(world, done.all, (world.folder / "lines.json").read_text())
    for call in world.tools():
        no_key_in(world, " ".join(call["argv"]))
    pnpm, = world.tools("pnpm")
    no_key_in(world, json.dumps(pnpm["env"]))
    assert {"--frozen-lockfile", "--ignore-scripts"} <= set(pnpm["argv"])
    for call in world.tools("wrangler"):
        assert set(call["env"].values()) & world.secrets() == {KEYS["cloudflare"]}
        assert "INFISICAL_TOKEN" not in call["env"] and call["env"]["HOME"] != str(world.home)


def test_the_list_is_one_file_that_only_we_can_read(world):
    make(world)
    files = {p.name: stat.S_IMODE(p.stat().st_mode) for p in world.folder.iterdir()}
    assert files["lines.json"] == 0o600 and set(files) == {"lines.json", "settings.json", "lock", "act.lock"}


@pytest.mark.parametrize("fault", [
    r"POST /client/v4/.*/d1/database", r"POST /wrangler", r"POST /api/v3/.*", r"PUT /client/v4/.*/secrets",
    r"GET /client/v4/.*/settings", r"GET /healthz", r"GET /meta/webhook", r"GET /v1/admin/line"])
def test_a_making_that_stops_leaves_nothing_unlisted_and_can_be_finished_or_removed(world, fault):
    world.faults[fault] = (500, "no")
    done = world.run("make", "--box", "boxzero000", "--contact", "c", "--name", "A Business", "--commit", world.commits[0])
    assert done.returncode == 1
    (line, row), = world.lines()["lines"].items()
    assert row["state"] == "making" and standing(world) <= {line} and line in done.all
    assert world.run("ticket", line).returncode == 1
    world.faults.clear()
    again = world.run("make", "--again", line, "--commit", world.commits[0])
    assert again.returncode == 0, again.all
    assert world.lines()["lines"][line]["state"] == "standing" and len(world.stores) == len(world.gateways) == 1
    assert list(world.vault.values()) == [world.gateways[line]["secrets"]["ADMIN_TOKEN"]]


@pytest.mark.parametrize("fault", [r"POST /client/v4/.*/d1/database", r"POST /wrangler", r"PUT /client/v4/.*/secrets"])
def test_a_making_that_stopped_can_be_taken_away(world, fault):
    world.faults[fault] = (500, "no")
    world.run("make", "--box", "boxzero000", "--contact", "c", "--name", "A Business", "--commit", world.commits[0])
    world.faults.clear()
    line, = world.lines()["lines"]
    done = world.run("remove", line, line)
    assert done.returncode == 0, done.all
    assert standing(world) == set() and world.lines()["lines"] == {}


def an_old_list(world, line):
    """A list saved while the line was being made, put back after a customer has joined."""
    world.join(line)
    world.gateways[line]["door"].update(state="open")
    world.edit(lambda data: data["lines"][line].update(state="making", account=None, joined=None))


def test_make_again_never_writes_over_the_key_that_seals_a_customers(world):
    line = make(world)
    an_old_list(world, line)
    keys, vault = dict(world.gateways[line]["secrets"]), dict(world.vault)
    world.faults["GET /v1/admin/line"] = (500, "no")   # it cannot say whether somebody has joined
    done = world.run("make", "--again", line, "--commit", world.commits[0])
    assert done.returncode == 1 and world.gateways[line]["secrets"] == keys and world.vault == vault, done.all
    world.faults.clear()
    done = world.run("make", "--again", line, "--commit", world.commits[1])
    assert done.returncode == 1 and "a number has joined" in done.all
    assert world.gateways[line]["secrets"] == keys and world.vault == vault
    row = world.lines()["lines"][line]
    assert row["state"] == "standing" and row["account"] == "200000000000002"   # the list is set right
    assert world.gateways[line]["config"]["vars"]["LINE_COMMIT"] == world.commits[0] == row["commit"]


def without_key_names(world, line):
    """Cloudflare answers what the gateway is made of, and leaves the keys out."""
    config = world.gateways[line]["config"]
    return lambda method, path, body: (200, {"success": True, "result": {"bindings": [
        *({"type": "plain_text", "name": k, "text": v} for k, v in world.gateways[line]["config"]["vars"].items()),
        {"type": "d1", "name": "DB", "id": config["d1_databases"][0]["database_id"]}]}}) if line in world.gateways else None


def test_settings_that_name_no_key_do_not_prove_that_nobody_joined(world):
    line = make(world)
    an_old_list(world, line)
    keys, vault = dict(world.gateways[line]["secrets"]), dict(world.vault)
    world.faults[r"GET /client/v4/.*/settings"] = without_key_names(world, line)
    done = world.run("make", "--again", line, "--commit", world.commits[0])
    assert done.returncode == 1 and "a number has joined" in done.all, done.all
    assert world.gateways[line]["secrets"] == keys and world.vault == vault
    an_old_list(world, line)
    done = world.run("remove", line, line)
    assert done.returncode == 0 and world.lines()["left"][0]["at_meta"] == "taken back", done.all


@pytest.mark.parametrize("then", ["make --again", "remove"])
@pytest.mark.parametrize("stops_at", ["META_APP_SECRET", "META_VERIFY_TOKEN", "ADMIN_TOKEN", "WRAP_KEY", "the vault"])
def test_a_making_broken_off_between_its_keys_ends_well(world, stops_at, then):
    """The vault gets the admin key last. So a line whose admin key lies there has a gateway that can say whether somebody joined."""
    if stops_at == "the vault":
        world.faults[r"POST /api/v3/.*"] = (500, "no")
    else:
        world.faults[r"PUT /client/v4/.*/secrets"] = lambda method, path, body: (500, "no") if body["name"] == stops_at else None
    assert world.run("make", "--box", "boxzero000", "--contact", "c", "--name", "A Business", "--commit", world.commits[0]).returncode == 1
    line, = world.lines()["lines"]
    assert world.vault == {} and line in world.gateways
    world.faults.clear()
    if then == "remove":
        done = world.run("remove", line, line)
        assert done.returncode == 0 and standing(world) == set(), done.all
        assert world.lines()["left"][0]["at_meta"] == "never joined"
    else:
        done = world.run("make", "--again", line, "--commit", world.commits[0])
        assert done.returncode == 0 and set(world.gateways[line]["secrets"]) == SECRETS, done.all
        assert list(world.vault.values()) == [world.gateways[line]["secrets"]["ADMIN_TOKEN"]]


def test_the_gateway_is_asked_again_after_the_deploy_and_before_a_key_is_written(world):
    line = make(world)
    an_old_list(world, line)
    keys, silent = dict(world.gateways[line]["secrets"]), [1]
    world.faults["GET /v1/admin/line"] = lambda method, path, body: (500, "no") if silent and silent.pop() else None
    done = world.run("make", "--again", line, "--commit", world.commits[1])
    assert done.returncode == 1 and "a number has joined" in done.all and world.gateways[line]["secrets"] == keys
    assert world.lines()["lines"][line]["commit"] == world.commits[1] == world.gateways[line]["config"]["vars"]["LINE_COMMIT"]


def test_a_making_that_stopped_after_its_keys_keeps_them(world):
    world.faults["GET /healthz"] = (500, "no")
    world.run("make", "--box", "boxzero000", "--contact", "c", "--name", "A Business", "--commit", world.commits[0])
    line, = world.lines()["lines"]
    keys = dict(world.gateways[line]["secrets"])
    world.faults.clear()
    assert world.run("make", "--again", line, "--commit", world.commits[0]).returncode == 0
    after = world.gateways[line]["secrets"]
    assert {name for name in keys if keys[name] != after[name]} == {"META_VERIFY_TOKEN"}


def test_remove_asks_the_gateway_and_not_an_old_list_whether_somebody_joined(world):
    line = make(world)
    an_old_list(world, line)
    world.faults[HELD] = (500, "no")
    done = world.run("remove", line, line)
    assert done.returncode == 1 and world.gateways[line]["key"] == "held" and line in world.stores, done.all
    world.faults.clear()
    done = world.run("remove", line, line)
    assert done.returncode == 0, done.all
    assert standing(world) == set() and world.lines()["left"][0]["at_meta"] == "taken back"


def test_an_unfinished_line_that_never_answers_can_still_be_taken_away(world):
    world.faults[r"[A-Z]+ /v1/.*"] = (500, "no")
    world.run("make", "--box", "boxzero000", "--contact", "c", "--name", "A Business", "--commit", world.commits[0])
    line, = world.lines()["lines"]
    done = world.run("remove", line, line)
    assert done.returncode == 1 and "--without-meta" in done.all and line in world.gateways
    done = world.run("remove", line, line, "--without-meta")
    assert done.returncode == 0 and standing(world) == set(), done.all
    assert world.lines()["left"][0]["at_meta"] == "not known: the gateway did not answer"


def test_close_all_believes_no_old_list(world):
    line = make(world)
    an_old_list(world, line)
    world.faults[HELD] = (500, "no")
    done = world.run("close", "--all")
    assert done.returncode == 1 and "NOT CONFIRMED" in done.stdout


def test_status_counts_a_line_that_is_not_finished_as_wrong(world):
    world.faults["GET /meta/webhook"] = (500, "no")
    world.run("make", "--box", "boxzero000", "--contact", "c", "--name", "A Business", "--commit", world.commits[0])
    line, = world.lines()["lines"]
    world.faults.clear()
    done = world.run("status")
    assert done.returncode == 1 and f"make --again {line}" in done.stdout
    world.join(line)
    world.edit(lambda data: data["lines"][line].update(state="leaving", done=["held"]))
    done = world.run("status")
    assert done.returncode == 1 and f"remove {line} {line}" in done.stdout


def test_the_commands_that_are_printed_run_as_they_are_printed(world):
    guide = (PROGRAM.parent / "INSTALL.md").read_text().split("## The proof that it stands")[1].split("## ")[0]
    shown = [row.removeprefix("python3 -I wa-line.py ") for row in guide.splitlines() if row.startswith("python3 -I wa-line.py ")]
    assert len(shown) == 3 and any(row.startswith("make --dry") for row in shown)
    for row in shown:
        done = world.run(*shlex.split(row.replace("<merged commit>", world.commits[0])), vault=None)
        assert done.returncode == 0 and done.opened == set() and not world.calls, done.all
    world.faults["GET /meta/webhook"] = (500, "no")
    world.run("make", "--box", "boxzero000", "--contact", "c", "--name", "A Business", "--commit", world.commits[0])
    line, = world.lines()["lines"]
    world.faults.clear()
    again = re.search(rf"make --again {line} --commit [0-9a-f]{{40}}", world.run("status").stdout)[0]
    assert world.run(*again.split()).returncode == 0 and world.lines()["lines"][line]["state"] == "standing"


def test_make_again_is_only_for_a_making_that_stopped(world):
    line = make(world)
    before = dict(world.gateways[line]["secrets"])
    done = world.run("make", "--again", line, "--commit", world.commits[0])
    assert done.returncode == 1 and world.gateways[line]["secrets"] == before


@pytest.mark.parametrize("args, word", [
    (["--box", "boxone0001", "--contact", "c", "--name", "A Business"], "has a line"),
    (["--box", "boxzero000", "--name", "A Business", "--contact", "EAAG" + "x" * 40], "looks like a key"),
    (["--box", "boxzero000", "--name", "A Business", "--contact", "two\nlines"], "one plain line"),
    (["--box", "boxzero000", "--contact", "c"], "--name"),
    (["--box", "boxzero000", "--contact", "c", "--name", ""], "--name"),
    (["--box", "boxzero000", "--contact", "c", "--name", "x" * 81], "80"),
    (["--box", "boxzero000", "--contact", "c", "--name", "two\nlines"], "one plain line"),
    (["--box", "boxone001", "--contact", "c", "--name", "A Business"], "ten signs"),
    (["--box", "boxone0001x", "--contact", "c", "--name", "A Business"], "ten signs"),
    (["--box", "a-mac-of-ours", "--contact", "c", "--name", "A Business"], "ten signs"),
])
def test_make_refuses_before_it_touches_anything(world, args, word):
    make(world)
    calls = len(world.calls)
    done = world.run("make", *args, "--commit", world.commits[0])
    assert done.returncode == 1 and word in done.all and len(world.calls) == calls and len(world.lines()["lines"]) == 1


def test_a_gateway_that_says_yes_to_any_word_does_not_meet_metas_check(world):
    world.faults["GET /meta/webhook"] = lambda method, path, body: (200, world.challenge)
    done = world.run("make", "--box", "boxzero000", "--contact", "c", "--name", "A Business", "--commit", world.commits[0])
    assert done.returncode == 1 and "Meta's check" in done.all


@pytest.mark.parametrize("plan, stands, word", [("free", 4, "5 of 5 timed jobs"), ("free", 9, "10 of 10 stores"), ("paid", 99, "100 of 100 addresses")])
def test_make_stops_before_it_makes_anything_when_the_account_is_full(world, plan, stands, word):
    """The Dynasty number's own gateway, store, address and timed job take one place each."""
    world.write_settings(cloudflare_plan=plan)
    signs = "abcdefghjkmnpqrstuvwxyz"
    names = [f"wa-{signs[n // 23]}{signs[n % 23]}aaaaaa" for n in range(stands)]
    if "jobs" in word:
        world.gateways = {name: {"secrets": {}} for name in names}
    if "stores" in word:
        world.stores = {name: f"{n:08x}-0000-4000-8000-000000000000" for n, name in enumerate(names)}
    if "addresses" in word:
        world.addresses = {f"{name}.lines.example": str(n) for n, name in enumerate(names)}
    args = ["make", "--box", "boxzero000", "--contact", "c", "--name", "A Business", "--commit", world.commits[0]]
    done = world.run(*args)
    assert done.returncode == 1 and "no room for one more line" in done.all and word in done.all
    assert not world.tools() and not (world.folder / "lines.json").exists() and not [m for m, _, _ in world.calls if m != "GET"]
    world.gateways.pop(names[0], None), world.stores.pop(names[0], None), world.addresses.pop(f"{names[0]}.lines.example", None)
    done = world.run(*args)
    assert done.returncode == 0, done.all


@pytest.mark.parametrize("act", ["make", "roll"])
@pytest.mark.parametrize("which", ["aside", "short", "unknown", "too old"])
def test_only_a_whole_commit_of_main_is_ever_deployed(world, act, which):
    line = make(world)
    tools, commit = len(world.tools()), {"aside": world.commits[2], "short": world.commits[0][:12], "unknown": "f" * 40, "too old": world.commits[3]}[which]
    args = ["roll", line] if act == "roll" else ["make", "--box", "boxzero000", "--contact", "c", "--name", "A Business"]
    done = world.run(*args, "--commit", commit)
    assert done.returncode == 1 and len(world.tools()) == tools and len(world.stores) == 1


def test_a_store_two_customers_might_share_stops_the_deploy(world, tmp_path_factory):
    clone, commits = make_repo(tmp_path_factory.mktemp("own"), 'kv_namespaces = [{ binding = "K", id = "x" }]\n')
    world.write_settings(packs_repo=str(clone))
    done = world.run("make", "--box", "boxzero000", "--contact", "c", "--name", "A Business", "--commit", commits[1])
    assert done.returncode == 1 and "kv_namespaces" in done.all and not world.stores


# -- the dry form -----------------------------------------------------------------------------------


@pytest.mark.parametrize("args", [
    ["make", "--box", "boxnew0000", "--contact", "c", "--name", "A Business", "--commit", "COMMIT"], ["mark", "LINE", "--by", "x", "--day", "DAY", "--how", "switch"],
    ["ticket", "LINE"], ["enroll", "LINE"], ["status"], ["status", "LINE"], ["close", "LINE"], ["close", "--all"], ["open", "LINE"],
    ["roll", "LINE", "--commit", "COMMIT"], ["roll", "--all", "--commit", "COMMIT"], ["remove", "LINE", "LINE"]])
def test_a_dry_run_touches_nothing_and_opens_no_key(world, args):
    line = make(world)
    mark(world, line)
    before = [len(world.calls), len(world.tools()), (world.folder / "lines.json").read_bytes()]
    args = [{"LINE": line, "COMMIT": world.commits[1], "DAY": day()}.get(arg, arg) for arg in args]
    done = world.run(*args, "--dry", vault=None)
    assert done.returncode == 0, done.all
    assert "would" in done.stdout and done.opened == set()
    assert before == [len(world.calls), len(world.tools()), (world.folder / "lines.json").read_bytes()]


def test_a_dry_make_on_a_new_mac_makes_no_file(world):
    before = sorted(p.name for p in world.folder.iterdir())
    done = world.run("make", "--box", "boxzero000", "--contact", "c", "--name", "A Business", "--commit", world.commits[0], "--dry", vault=None)
    assert done.returncode == 0 and sorted(p.name for p in world.folder.iterdir()) == before


# -- the mark and the ticket --------------------------------------------------------------------------


@pytest.mark.parametrize("ago, given", [(None, False), (32, False), (31, True), (0, True)])
def test_a_ticket_is_given_only_on_a_young_no_training_mark(world, ago, given):
    line = make(world)
    if ago is not None:
        mark(world, line, 0)
        world.edit(lambda data: data["lines"][line]["mark"].update(day=day(ago)))
    calls = len(world.calls)
    done = world.run("ticket", line)
    assert (done.returncode == 0) is given, done.all
    assert world.gateways[line]["tickets"] == (1 if given else 0)
    if given:
        assert done.stdout == f"For Padaria São João, answered by the box boxone0001:\nhttps://example.com/whatsapp/connect#{line[3:]}.{1:043d}\n"
    else:
        assert len(world.calls) == calls and "no-training" in done.all and done.stdout == ""


@pytest.mark.parametrize("when, word", [(-1, "future"), (32, "31 days"), ("28.12.2026", "YYYY-MM-DD")])
def test_a_mark_has_a_real_and_young_day(world, when, word):
    line = make(world)
    done = world.run("mark", line, "--by", "x", "--day", day(when) if isinstance(when, int) else when, "--how", "plan")
    assert done.returncode == 1 and word in done.all and world.lines()["lines"][line]["mark"] is None


def test_the_mark_keeps_the_day_who_saw_it_and_how_and_the_gateway_learns_the_day(world):
    line = make(world)
    mark(world, line, 3)
    assert world.lines()["lines"][line]["mark"] == {"day": day(3), "by": "A Person", "how": "plan"}
    assert world.gateways[line]["no_training"] == day(3)


@pytest.mark.parametrize("fault", [(404, {"error": "not_found"}), (0, ""), (200, {"no_training": "2020-01-01"}), (200, {})])
def test_a_mark_that_the_gateway_did_not_take_is_said(world, fault):
    line = make(world)
    world.faults["POST /v1/admin/line"] = fault
    done = world.run("mark", line, "--by", "x", "--day", day(), "--how", "plan")
    assert done.returncode == 1 and "gateway did not take it" in done.all and "run it again" in done.all
    assert world.lines()["lines"][line]["mark"]["day"] == day()
    world.faults.clear()
    seen = world.run("status", line)
    assert seen.returncode == 1 and f"WRONG: the gateway does not know the no-training mark of {day()}: run mark again" in seen.stdout
    mark(world, line)
    assert world.run("status", line).returncode == 0


def test_no_mark_without_a_gateway_that_stands(world):
    world.faults["POST /wrangler"] = (500, "no")
    world.run("make", "--box", "boxzero000", "--contact", "c", "--name", "A Business", "--commit", world.commits[0])
    line, = world.lines()["lines"]
    done = world.run("mark", line, "--by", "x", "--day", day(), "--how", "plan")
    assert done.returncode == 1 and world.lines()["lines"][line]["mark"] is None


def test_a_ticket_carries_the_name_that_belongs_to_its_line(world):
    """A slip of the line gives the other business's link, under the other business's name."""
    one, two = make(world), make(world, "boxtwo0002", name="  Oficina   do Zé ")
    mark(world, two)
    assert world.run("ticket", two, "--name", "Padaria São João").returncode == 2
    done = world.run("ticket", two)
    assert done.returncode == 0 and done.stdout.startswith("For Oficina do Zé, answered by the box boxtwo0002:\n"), done.all
    assert world.lines()["lines"][two]["name"] == "Oficina do Zé" and "Oficina do Zé" in world.run("status", two).stdout
    assert world.gateways[one]["tickets"] == 0


@pytest.mark.parametrize("kept", [{}, {"name": "Another Business"}])
def test_no_link_when_the_gateway_did_not_keep_the_name(world, kept):
    """A gateway of an older version takes the call and drops the name without a word."""
    line = make(world)
    mark(world, line)
    world.faults["POST /v1/admin/signup-tickets"] = (200, {"ticket": "t" * 43, "expires_at": 1, **kept})
    done = world.run("ticket", line)
    assert done.returncode == 1 and "t" * 43 not in done.all and "did not keep the name" in done.all


def test_a_key_in_the_place_of_the_ticket_is_not_printed(world):
    line = make(world)
    mark(world, line)
    key = world.gateways[line]["secrets"]["ADMIN_TOKEN"]
    world.faults["POST /v1/admin/signup-tickets"] = (200, {"ticket": key, "expires_at": 1, "name": "Padaria São João"})
    done = world.run("ticket", line)
    assert len(key) == 43 and done.returncode == 1 and key not in done.all


def test_no_ticket_for_a_line_that_has_its_number(world):
    line = make(world)
    mark(world, line)
    world.join(line)
    done = world.run("ticket", line)
    assert done.returncode == 1 and "signed_up" in done.all and done.stdout == ""


# -- the switch ----------------------------------------------------------------------------------------


def test_close_holds_the_door_and_open_only_lets_go(world):
    line = make(world)
    door = world.gateways[line]["door"]
    door.update(state="open")
    done = world.run("close", line)
    assert done.returncode == 0 and door["state"] == "held" and done.opened == set()
    done = world.run("open", line)
    assert done.returncode == 0 and door["state"] == "closed" and "the box opens it" in done.stdout


def test_close_all_tries_every_line_and_names_each_that_did_not_confirm(world):
    lines = [make(world, f"boxnumber{n}") for n in range(3)]
    for line in lines:
        world.gateways[line]["door"].update(state="open")
    world.gateways[lines[0]]["secrets"]["ADMIN_TOKEN"] = "another-made-up-admin-key-0123456789"
    done = world.run("close", "--all")
    assert done.returncode == 1
    assert [world.gateways[line]["door"]["state"] for line in lines] == ["open", "held", "held"]
    assert re.search(rf"{lines[0]}.*NOT CONFIRMED", done.stdout) and done.stdout.count("held") == 2


def test_close_all_reaches_a_line_that_is_on_no_list(world):
    """A lost list must not leave a customer's assistant running: the vault still knows each line."""
    line = make(world)
    world.gateways[line]["door"].update(state="open")
    (world.folder / "lines.json").unlink()
    done = world.run("close", "--all")
    assert done.returncode == 0 and world.gateways[line]["door"]["state"] == "held"
    assert line in done.stdout and "ON NO LIST" in done.stdout


def test_close_all_raises_no_alarm_for_a_line_whose_part_is_over(world):
    stays, line = make(world), make(world, "boxtwo0002")
    world.join(line)
    world.faults[FAILS["gateway"]] = (500, "no")
    assert world.run("remove", line, line).returncode == 1 and f"{line}.lines.example" not in world.addresses
    done = world.run("close", "--all")
    assert done.returncode == 0 and "NOT CONFIRMED" not in done.stdout and world.gateways[stays]["door"]["state"] == "held"


def test_a_switch_is_believed_only_when_it_reads_back(world):
    line = make(world)
    world.gateways[line]["door"].update(state="open")
    world.faults[HELD] = (200, {"door": {"state": "held", "why": "us"}, "key": "none"})
    done = world.run("close", line)
    assert done.returncode == 1 and "NOT CONFIRMED" in done.stdout


def test_close_works_while_a_roll_is_running(world):
    line = make(world)
    results = []

    def close_now(method, path, body):
        if body["act"] == "deploy" and not results:
            results.append(None)
            world.lock.release()   # the stand-in answers one call at a time
            try:
                results.append(world.run("close", line).returncode)
            finally:
                world.lock.acquire()
        return None
    world.faults["POST /wrangler"] = close_now
    done = world.run("roll", line, "--commit", world.commits[1])
    assert results == [None, 0] and world.gateways[line]["door"]["state"] == "held", done.all


# -- the box's key ---------------------------------------------------------------------------------------


def spend(world, line, code):
    """What the gateway answers to somebody who comes with this code."""
    return world.gateway(world.gateways[line], "POST", "/v1/enroll", {}, "", {"code": code, "name": "somebody"})[0]


def test_enroll_gives_the_box_one_key_and_shows_none(world):
    line = make(world)
    done = world.run("enroll", line)
    assert done.returncode == 0, done.all
    runner, = world.tools("runner")
    code = re.search(r"MADE-UPCD-\d{4}-0001", runner["text"])[0]
    assert runner["argv"][0] == "boxone0001" and code not in " ".join(runner["argv"]) and code not in done.all
    assert "a note that is not sent" not in runner["text"] and not set(runner["env"].values()) & world.secrets()
    assert (world.box / "said").read_text() == "service restart whatsapp-clients\n"
    assert "holds its one key" in done.stdout and done.opened == {"cloudflare/api-token"}
    # The runner keeps that text for good, and the code in it is good for nothing.
    assert spend(world, line, code) == 403
    again = world.run("enroll", line)
    assert again.returncode == 1 and "--again" in again.all and len(world.tools("runner")) == 1


@pytest.mark.parametrize("fault", ["refused", "broken off", "not answered"])
def test_the_code_is_over_however_the_enrolment_failed(world, fault):
    line = make(world)
    if fault == "refused":
        world.replace("box/enroll.py", "import sys; sys.exit(1)")
    else:   # the runner takes the text, and nothing comes back, or not all of it
        keeps = "import pathlib, sys; pathlib.Path(sys.argv[0]).with_name('kept').write_text(open('/dev/stdin').read()); "
        world.replace("runner.py", keeps + ("sys.exit(1)" if fault == "broken off" else "print('TIMEOUT: no answer')"))
    done = world.run("enroll", line)
    text = world.tools("runner")[0]["text"] if fault == "refused" else (world.home / "tools/kept").read_text()
    code = re.search(r"MADE-UPCD-\d{4}-0001", text)[0]
    assert done.returncode == 1 and spend(world, line, code) == 403 and code not in done.all


@pytest.mark.parametrize("told", ["not tried", "not enrolled"])
def test_the_boxs_lasting_key_is_seen_nowhere(world, told):
    line = make(world)
    world.box_says(told)
    done = world.run("enroll", line)
    assert done.returncode == (0 if told == "not tried" else 1), done.all
    assert ("POST", f"{line}.lines.example", "/v1/enroll") in world.calls   # the box came, and was given the key
    assert world.tables[world.stores[line]].execute("SELECT COUNT(*) FROM credentials WHERE revoked_at IS NULL").fetchone() == (1,)
    seen = world.run("status", line)
    for text in (done.all, seen.all, world.log.read_text(), (world.folder / "lines.json").read_text(), json.dumps(world.vault)):
        assert CREDENTIAL not in text and CREDENTIAL[4:20] not in text


def test_a_key_counts_as_seen_only_when_the_box_has_used_it(world):
    line = make(world)
    assert world.run("enroll", line).returncode == 0
    assert "box's key: issued, not yet seen from the box" in world.run("status", line).stdout
    store = world.tables[world.stores[line]]
    store.execute("UPDATE door SET city_id = (SELECT id FROM cities)")   # the box has opened the door with it
    assert "box's key: in use" in world.run("status", line).stdout


def test_a_box_that_says_its_key_works_has_been_seen(world):
    line = make(world)
    world.box_says("ok")
    assert world.run("enroll", line).returncode == 0 and "box's key: in use" in world.run("status", line).stdout


def test_a_lost_answer_is_mended_by_a_second_enroll(world):
    """The gateway gave the key out, and it never reached the box."""
    line = make(world)
    world.box_says("not enrolled")
    assert world.run("enroll", line).returncode == 1
    live = "SELECT COUNT(*) FROM credentials WHERE revoked_at IS NULL"
    store = world.tables[world.stores[line]]
    assert store.execute(live).fetchone() == (1,)
    world.box_says("not tried")
    done = world.run("enroll", line)
    assert done.returncode == 1 and "--again" in done.all
    done = world.run("enroll", line, "--again")
    assert done.returncode == 0, done.all
    assert store.execute(live).fetchone() == (1,) and store.execute("SELECT COUNT(*) FROM credentials").fetchone() == (2,)


def test_a_key_that_opened_the_door_is_not_taken_back_by_a_second_enroll(world):
    line = make(world)
    assert world.run("enroll", line).returncode == 0
    store = world.tables[world.stores[line]]
    store.execute("UPDATE door SET city_id = (SELECT id FROM cities)")
    done = world.run("enroll", line, "--again")
    assert done.returncode == 1 and "moved in the store" in done.all
    assert store.execute("SELECT COUNT(*) FROM credentials WHERE revoked_at IS NULL").fetchone() == (1,)


def test_a_preamble_without_a_last_newline_is_carried_whole(world):
    line = make(world)
    preamble = world.home / "tools/preamble.sh"
    preamble.write_text(preamble.read_text().rstrip("\n"))
    done = world.run("enroll", line)
    assert done.returncode == 0, done.all


@pytest.mark.parametrize("state, words", [("held", "The door is HELD"), ("open", "The door is open"), ("closed", "The door is closed until")])
def test_enroll_says_the_door_as_it_was_read(world, state, words):
    line = make(world)
    world.gateways[line]["door"].update(state=state)
    assert words in world.run("enroll", line).stdout


@pytest.mark.parametrize("spoil", ["enroll.py", "status", "silent", "gateway", "runner", "preamble"])
def test_enroll_believes_only_what_reads_back_at_the_gateway(world, spoil):
    line = make(world)
    if spoil == "enroll.py":
        world.replace("box/enroll.py", "import sys; sys.exit('MADE-UPCD')")
    elif spoil == "status":
        world.box_says("not enrolled")
    elif spoil == "silent":
        (world.box / "status").write_text("")
    elif spoil == "gateway":   # the box says yes, and the gateway never saw it
        world.replace("box/enroll.py", "")
    elif spoil == "runner":
        world.replace("runner.py", "import sys; print(open('/dev/stdin').read()); sys.exit(3)")
    else:
        (world.home / "tools/preamble.sh").write_text("exit 3\n")
    done = world.run("enroll", line)
    assert done.returncode == 1 and "holds its one key" not in done.all and "MADE-UPCD" not in done.all


def test_the_code_is_short_lived_before_it_leaves_and_over_after_a_failure(world):
    """The box runner keeps the text of every command for good, and the code stands in it."""
    line = make(world)
    store = world.tables[world.stores[line]]
    live = "SELECT COUNT(*) FROM enroll_codes WHERE used_at IS NULL AND expires_at > unixepoch()"
    world.replace("box/enroll.py", """
import json, pathlib, sys, urllib.request
where = json.loads((pathlib.Path(sys.argv[0]).parent / "where.json").read_text())
urllib.request.urlopen(f"http://127.0.0.1:{where['port']}/look")
sys.exit(1)
""")
    seen = []
    world.faults["GET /look"] = lambda method, path, body: seen.append(
        store.execute("SELECT expires_at - unixepoch() FROM enroll_codes").fetchall()) or (200, "")
    done = world.run("enroll", line)
    assert done.returncode == 1 and len(seen) == 1 and 0 < seen[0][0][0] <= 600
    assert store.execute(live).fetchone() == (0,)
    # A code that could not be cut short goes to no box, and that is what is said.
    world.faults[r"POST /client/v4/.*/query"] = (500, "no")
    runs = len(world.tools("runner"))
    done = world.run("enroll", line)
    assert done.returncode == 1 and len(world.tools("runner")) == runs
    assert "was sent to no box" in done.all and "ten minutes" not in done.all


def test_a_code_that_could_not_be_ended_does_not_turn_a_good_enroll_into_a_fault(world):
    line, asked = make(world), []

    def fails_after_the_box_came(method, path, body):
        asked.append(body["sql"])
        return (500, {"success": False}) if "expires_at = 0" in body["sql"] else None
    world.faults[r"POST /client/v4/.*/query"] = fails_after_the_box_came
    done = world.run("enroll", line)
    assert done.returncode == 0 and "holds its one key" in done.stdout and "could not be ended" in done.all, done.all
    assert len(asked) == 3 and "ten minutes" in done.all


def test_what_the_runner_says_is_passed_on_without_the_code_and_the_owners_yes_goes_to_it(world):
    line = make(world)
    world.replace("runner.py", "import sys; sys.exit('REFUSED: ask the owner first ' + open('/dev/stdin').read()[-90:])")
    done = world.run("enroll", line)
    assert done.returncode == 1 and "MADE-UPCD" not in done.all and "(a key)" in done.all
    # A key of somebody else's, which this program cannot know.
    world.replace("runner.py", "import sys; sys.exit('no answer with X-Key: a-made-up-key-of-the-hosts-0123456789')")
    done = world.run("enroll", line)
    assert "no answer with X-Key" in done.all and "0123456789" not in done.all
    world.replace("runner.py", "import json, sys; sys.exit('SAID ' + json.dumps(sys.argv[-2:]))")
    done = world.run("enroll", line, "--owner-yes", "boxone0001 answered here: set-up")
    assert '["--owner-yes", "boxone0001 answered here: set-up"]' in done.all


# -- rolling -------------------------------------------------------------------------------------------


def test_roll_puts_the_tables_in_first_and_keeps_keys_and_door(world):
    line = make(world)
    gateway = world.gateways[line]
    gateway["door"].update(state="held", why="us")
    keys = dict(gateway["secrets"])
    before = len(world.tools("wrangler"))
    done = world.run("roll", line, "--commit", world.commits[1])
    gateway = world.gateways[line]
    assert done.returncode == 0, done.all
    assert [row["argv"][0] for row in world.tools("wrangler")][before:] == ["d1", "deploy"]
    assert world.migrations == ["0001_x.sql", "0002_x.sql"] and gateway["config"]["vars"]["LINE_COMMIT"] == world.commits[1]
    assert gateway["secrets"] == keys and gateway["door"]["state"] == "held"
    assert world.lines()["lines"][line]["commit"] == world.commits[1]
    assert done.opened == {"cloudflare/api-token"}


@pytest.mark.parametrize("fault", ["tables", "deploy", "ill", "door"])
def test_roll_all_stops_at_the_first_that_is_not_well(world, fault):
    lines = sorted(make(world, f"boxnumber{n}") for n in range(3))
    seen = []

    def second(method, path, body):
        seen.append(body["config"]["name"])
        ours = body["config"]["name"] == lines[1]
        if ours and fault in ("tables", "deploy") and body["act"] == fault:
            return 500, "no"
        if ours and body["act"] == "deploy" and fault == "ill":
            world.faults["GET /healthz"] = (503, {"error": "not_configured"})
        if ours and body["act"] == "deploy" and fault == "door":
            world.gateways[lines[1]]["door"].update(state="open")
        return None
    world.faults["POST /wrangler"] = second
    done = world.run("roll", "--all", "--commit", world.commits[1])
    assert done.returncode == 1 and lines[2] not in seen
    ran = [world.gateways[line]["config"]["vars"]["LINE_COMMIT"] for line in lines]
    assert ran[0] == world.commits[1] and ran[2] == world.commits[0]
    assert world.lines()["lines"][lines[1]]["commit"] == world.commits[0]   # the last version that was well
    assert f"Not touched: {lines[2]}" in done.all and f"roll {lines[1]} --commit {world.commits[0]}" in done.all


def test_a_deploy_that_cloudflare_does_not_show_is_not_believed(world):
    line = make(world)
    world.faults[r"GET /client/v4/.*/settings"] = (200, {"success": True, "result": {"bindings": [
        {"type": "plain_text", "name": "LINE_MODE", "text": "clients"}, {"type": "plain_text", "name": "LINE_COMMIT", "text": world.commits[0]},
        {"type": "d1", "name": "DB", "id": world.stores[line]}]}})
    done = world.run("roll", line, "--commit", world.commits[1])
    assert done.returncode == 1 and "does not show the gateway as it was deployed" in done.all


@pytest.mark.parametrize("old_answers, well", [(4, True), (99, False)])
def test_a_roll_waits_until_the_new_version_itself_answers(world, old_answers, well):
    lines = sorted(make(world, f"boxnumber{n}") for n in range(2))
    world.old_answers = old_answers
    done = world.run("roll", "--all", "--commit", world.commits[1])
    listed = [world.lines()["lines"][line]["commit"] for line in lines]
    assert done.returncode == (0 if well else 1), done.all
    assert listed == ([world.commits[1]] * 2 if well else [world.commits[0]] * 2)
    assert well or world.gateways[lines[1]]["config"]["vars"]["LINE_COMMIT"] == world.commits[0]


@pytest.mark.parametrize("old_answers", [0, 1, 2])
def test_a_sick_new_version_is_not_covered_by_a_late_answer_of_the_old_one(world, old_answers):
    line = make(world)
    world.old_answers, world.sick = old_answers, world.commits[1]
    done = world.run("roll", line, "--commit", world.commits[1])
    assert done.returncode == 1 and "is not well (HTTP 500" in done.all
    assert world.lines()["lines"][line]["commit"] == world.commits[0]


def test_roll_all_goes_one_after_the_other_over_every_line(world):
    lines = sorted(make(world, f"boxnumber{n}") for n in range(2))
    before = len(world.tools())
    assert world.run("roll", "--all", "--commit", world.commits[1]).returncode == 0
    ran = world.tools()[before:]
    assert [row["tool"] for row in ran] == ["pnpm"] + ["wrangler"] * 4   # the program is fetched once
    assert {world.lines()["lines"][line]["commit"] for line in lines} == {world.commits[1]}


# -- the leaving ---------------------------------------------------------------------------------------


def outward(world, since):
    """The acts that change something outside, in order."""
    return [f"{method} {re.sub('/client/v4/accounts/[^/]+', '', path)}" for method, _, path in world.calls[since:] if method != "GET"]


def test_remove_goes_in_the_designs_order_and_leaves_nothing(world):
    stays, line = make(world), make(world, "boxtwo0002")
    world.join(line)
    world.gateways[line]["door"].update(state="open")
    assert world.run("enroll", line).returncode == 0
    kept = json.dumps([world.gateways[stays], world.stores[stays]])
    store, address, calls = world.stores[line], world.addresses[f"{line}.lines.example"], len(world.calls)
    done = world.run("remove", line, line)
    assert done.returncode == 0, done.all
    assert outward(world, calls) == [
        "POST /v1/admin/door", *[f"POST /d1/database/{store}/query"] * 2, *["POST /v1/admin/leave"] * 3, f"DELETE /workers/domains/{address}",
        f"DELETE /workers/scripts/{line}",
        f"DELETE /d1/database/{store}", f"DELETE /api/v3/secrets/raw/LINE_{line[3:].upper()}_ADMIN"]
    data = world.lines()
    assert standing(world) == {stays} == set(data["lines"])
    assert json.dumps([world.gateways[stays], world.stores[stays]]) == kept
    assert data["left"] == [{"line": line, "box": "boxtwo0002", "joined": day_of(1798500000), "left": day(), "at_meta": "taken back"}]
    assert "Disconnect Account" in done.stdout
    assert world.run("status", line).returncode == 1


def day_of(seconds):
    return datetime.fromtimestamp(seconds, timezone.utc).strftime("%Y-%m-%d")


@pytest.mark.parametrize("second", [None, "wa-aaaaaaaa"])
def test_remove_wants_the_name_twice_and_says_first_what_goes(world, second):
    line = make(world)
    calls = len(world.calls)
    done = world.run("remove", line, *([second] if second else []))
    assert done.returncode == 1 and len(world.calls) == calls and standing(world) == {line}
    for word in (line, "its store", "LINE_", "the row"):
        assert word in done.stdout


FAILS = {
    "overrides": r"POST /v1/admin/leave", "address": r"DELETE /client/v4/.*/workers/domains/.*", "gateway": r"DELETE /client/v4/.*/workers/scripts/.*",
    "store": r"DELETE /client/v4/.*/d1/database/.*", "vault": r"DELETE /api/v3/.*"}


@pytest.mark.parametrize("step", [*FAILS, "subscription", "key"])
def test_a_leaving_that_stops_keeps_the_door_shut_and_goes_on_where_it_stopped(world, step):
    line = make(world)
    world.join(line)
    world.gateways[line]["door"].update(state="open")
    if step in FAILS:
        world.faults[FAILS[step]] = (502, {"error": "meta_error", "success": False})
    else:
        world.faults[r"POST /v1/admin/leave"] = lambda method, path, body: (502, {"error": "meta_error"}) if body["step"] == step else None
    done = world.run("remove", line, line)
    assert done.returncode == 1 and world.lines()["lines"][line]["state"] == "leaving"
    if line in world.gateways:
        assert world.gateways[line]["door"]["state"] == "held"
    assert world.run("open", line).returncode == 1 and world.run("ticket", line).returncode == 1
    world.faults.clear()
    done = world.run("remove", line, line)
    assert done.returncode == 0, done.all
    assert standing(world) == set() == set(world.lines()["lines"])


def test_nothing_goes_before_the_door_is_held(world):
    line = make(world)
    world.join(line)
    world.faults[HELD] = (500, "no")
    calls = len(world.calls)
    done = world.run("remove", line, line)
    assert done.returncode == 1 and outward(world, calls) == ["POST /v1/admin/door"]
    assert world.lines()["lines"][line]["state"] == "standing" and f"roll {line}" in done.all


@pytest.mark.parametrize("what", ["address", "gateway", "store", "vault", "overrides", "subscription", "key"])
def test_an_answer_of_yes_is_not_enough_each_step_is_read_back(world, what):
    line = make(world)
    world.join(line)
    if what in FAILS and what != "overrides":
        world.faults[FAILS[what]] = (200, {"success": True, "result": None, "secret": {}})
    else:
        world.faults[r"POST /v1/admin/leave"] = lambda method, path, body: (200, {"step": what, "result": "gone"}) if body["step"] == what else None
    done = world.run("remove", line, line)
    assert done.returncode == 1 and world.lines()["lines"][line]["state"] == "leaving", done.all


def test_a_store_that_cloudflare_does_not_deny_by_its_own_code_is_not_gone(world):
    line = make(world)
    world.join(line)
    world.faults[r"GET /client/v4/.*/d1/database/wa-.*"] = lambda method, path, body: None if line in world.gateways else (404, {"success": False})
    done = world.run("remove", line, line)
    assert done.returncode == 1 and line in world.stores and world.lines()["lines"][line]["state"] == "leaving", done.all
    world.faults.clear()
    assert world.run("remove", line, line).returncode == 0 and standing(world) == set()


@pytest.mark.parametrize("result", ["key_refused", "no_answer"])
def test_a_key_that_meta_refuses_stops_the_leaving_once(world, result):
    line = make(world)
    world.join(line)
    world.faults[r"POST /v1/admin/leave"] = lambda method, path, body: (
        (200, {"step": body["step"], "result": result}) if body["step"] != "key" else world.gateways[line].update(subscribed=False))
    done = world.run("remove", line, line)
    assert done.returncode == 1 and world.gateways[line]["key"] == "held" and "--without-meta" in done.all, done.all
    done = world.run("remove", line, line, "--without-meta")
    assert done.returncode == 0, done.all
    assert standing(world) == set() and world.lines()["left"][0]["at_meta"] == f"not taken back: overrides ({result}), subscription ({result})"


@pytest.mark.parametrize("answer", [(200, {"success": True, "result": []}), (500, {"success": False})])
def test_a_list_without_the_gateway_is_no_proof_that_it_is_gone(world, answer):
    line = make(world)
    world.join(line)
    world.gateways[line]["door"].update(state="open")
    left = [2]

    def short_list(method, path, body):
        left[0] -= 1
        return answer if left[0] >= 0 else None
    world.faults[r"GET /client/v4/.*/workers/scripts"] = short_list
    calls = len(world.calls)
    done = world.run("remove", line, line)
    assert done.returncode == 0 and world.lines()["left"][0]["at_meta"] == "taken back", done.all
    assert outward(world, calls)[0] == "POST /v1/admin/door"


@pytest.mark.parametrize("answer", [
    (500, {"success": False}), (404, {"success": False}), (404, "not here"),
    (404, {"success": False, "errors": [{"code": 7003, "message": "No route for the URI"}]}),
    (404, {"success": False, "errors": [{"code": 7404, "message": "The database could not be found"}]})])   # another thing's no
def test_a_cloudflare_that_does_not_say_no_to_the_name_keeps_everything(world, answer):
    line = make(world)
    world.join(line)
    first = [1]
    world.faults[r"GET /client/v4/.*/workers/services/.*"] = lambda method, path, body: answer if first and first.pop() else None
    calls = len(world.calls)
    done = world.run("remove", line, line)
    assert done.returncode == 1 and outward(world, calls) == [] and world.lines()["lines"][line]["state"] == "standing"


def refusing(world, line, asked):
    """Meta takes the key and refuses the first act; the second one it does."""
    def answer(method, path, body):
        asked.append(body["step"])
        if body["step"] == "overrides":
            return 200, {"step": "overrides", "result": "refused", "meta_status": 400, "meta_code": 368}
        if body["step"] == "subscription":
            world.gateways[line].update(subscribed=False)
            return 200, {"step": "subscription", "result": "gone"}
        world.gateways[line].update(key="wiped")
        return 200, {"step": "key", "result": "gone"}
    return answer


def test_a_refusal_of_meta_stops_the_leaving_once_before_the_key_is_wiped(world):
    line, asked = make(world), []
    world.join(line)
    assert world.run("enroll", line).returncode == 0
    world.faults[r"POST /v1/admin/leave"] = refusing(world, line, asked)
    done = world.run("remove", line, line)
    assert done.returncode == 1 and asked == ["overrides", "subscription"], done.all
    assert "overrides: Meta refused it (400/368)" in done.all and "--without-meta" in done.all
    assert world.gateways[line]["key"] == "held" and world.gateways[line]["door"]["state"] == "held"
    assert world.tables[world.stores[line]].execute("SELECT COUNT(*) FROM credentials WHERE revoked_at IS NULL").fetchone() == (0,)
    # A refusal can pass: run again, Meta is asked again, and nothing of it stays in the list.
    world.faults.clear()
    done = world.run("remove", line, line)
    assert done.returncode == 0, done.all
    assert standing(world) == set() and world.lines()["left"][0]["at_meta"] == "taken back"


def test_a_refusal_that_stays_is_kept_in_the_list(world):
    line, asked = make(world), []
    world.join(line)
    world.faults[r"POST /v1/admin/leave"] = refusing(world, line, asked)
    done = world.run("remove", line, line, "--without-meta")
    assert done.returncode == 0 and asked == ["overrides", "subscription", "key"], done.all
    assert "NOT TAKEN BACK at Meta" in done.stdout and "overrides: Meta refused it (400/368)" in done.stdout
    assert standing(world) == set() and world.lines()["left"][0]["at_meta"] == "not taken back: overrides (refused)"


def test_a_run_that_stopped_after_the_key_was_wiped_is_finished_by_the_next(world):
    line, asked, failed = make(world), [], []
    world.join(line)
    world.faults[r"POST /v1/admin/leave"] = refusing(world, line, asked)
    world.faults[r"GET /v1/admin/line"] = lambda method, path, body: (
        failed.append(1) or (500, "no")) if world.gateways[line]["key"] == "wiped" and not failed else None
    assert world.run("remove", line, line, "--without-meta").returncode == 1 and failed
    done = world.run("remove", line, line)
    assert done.returncode == 0 and "stays for now" not in done.all, done.all
    assert standing(world) == set() and world.lines()["left"][0]["at_meta"] == "not taken back: overrides (refused)"


def test_a_key_that_is_wiped_already_is_not_asked_to_be_opened(world):
    line, failed = make(world), []
    world.join(line)

    def unreadable(method, path, body):
        if body["step"] != "key":
            return 200, {"step": body["step"], "result": "key_unreadable"}
        world.gateways[line].update(key="wiped")
        return 200, {"step": "key", "result": "gone"}
    world.faults[r"POST /v1/admin/leave"] = unreadable
    world.faults[r"GET /v1/admin/line"] = lambda method, path, body: (
        failed.append(1) or (500, "no")) if world.gateways[line]["key"] == "wiped" and not failed else None
    assert world.run("remove", line, line, "--without-meta").returncode == 1 and failed
    done = world.run("remove", line, line)
    assert done.returncode == 0 and "stays for now" not in done.all, done.all


@pytest.mark.parametrize("answer", [(404, {"error": "not_found"}), (500, "no"), (0, "")])
def test_a_fault_that_is_not_metas_is_no_reason_to_go_on_without_meta(world, answer):
    line = make(world)
    world.join(line)
    world.faults[r"POST /v1/admin/leave"] = answer
    for more in ([], ["--without-meta"]):
        done = world.run("remove", line, line, *more)
        assert done.returncode == 1 and "--without-meta" not in done.all, done.all
        assert (f"roll {line} --commit" in done.all) is (answer[0] != 0)   # a gateway that answers may be of a version without a way out
        assert world.gateways[line]["key"] == "held"


def test_a_meta_that_never_gives_a_clear_answer_does_not_keep_a_customer_for_good(world):
    line = make(world)
    world.join(line)
    world.faults[r"POST /v1/admin/leave"] = lambda method, path, body: (502, {"error": "meta_error"}) if body["step"] == "overrides" else None
    done = world.run("remove", line, line)
    assert done.returncode == 1 and "--without-meta" in done.all and world.gateways[line]["key"] == "held"
    done = world.run("remove", line, line, "--without-meta")
    assert done.returncode == 0, done.all
    assert standing(world) == set()
    assert world.lines()["left"][0]["at_meta"] == "not taken back: overrides (no_answer), subscription (no_answer)"


def test_a_sign_up_that_never_finished_can_be_removed(world):
    """The gateway has the key, and Meta has not confirmed the number: no account, no day."""
    line = make(world)
    world.join(line)
    world.gateways[line].update(joined_at=None, waba_id=None)
    seen = world.run("status", line)
    assert seen.returncode == 0 and "a sign-up has begun and is not finished" in seen.stdout, seen.all
    done = world.run("remove", line, line)
    assert done.returncode == 0, done.all
    assert standing(world) == set() and world.lines()["left"][0]["joined"] is None and world.lines()["left"][0]["at_meta"] == "taken back"


def test_a_key_the_gateway_cannot_open_stops_the_leaving_until_somebody_says_it_is_lost(world):
    line = make(world)
    world.join(line)
    world.faults[r"POST /v1/admin/leave"] = lambda method, path, body: (
        (200, {"step": body["step"], "result": "key_unreadable"}) if body["step"] != "key" else world.gateways[line].update(subscribed=False))
    done = world.run("remove", line, line)
    assert done.returncode == 1 and "WRAP_KEY" in done.all and "--without-meta" in done.all
    assert world.gateways[line]["key"] == "held" and world.gateways[line]["door"]["state"] == "held"
    done = world.run("remove", line, line, "--without-meta")
    assert done.returncode == 0, done.all
    assert standing(world) == set()
    assert world.lines()["left"][0]["at_meta"] == "not taken back: overrides (key_unreadable), subscription (key_unreadable)"
    assert "until the owner ends it himself" in done.stdout


def test_a_busy_gateway_is_asked_again(world):
    line = make(world)
    world.join(line)
    times = []

    def busy(method, path, body):
        times.append(body["step"])
        return (409, {"error": "busy"}) if len(times) < 4 else None
    world.faults[r"POST /v1/admin/leave"] = busy
    done = world.run("remove", line, line)
    assert done.returncode == 0 and times == ["overrides"] * 4 + ["subscription", "key"], done.all


def test_the_boxs_key_ends_before_anything_else_is_taken_back(world):
    line = make(world)
    world.join(line)
    assert world.run("enroll", line).returncode == 0
    store = world.tables[world.stores[line]]
    store.execute("INSERT INTO enroll_codes (code, city_name, created_at, expires_at) VALUES ('X', 'x', 1, 9e9)")
    world.faults[r"POST /v1/admin/leave"] = (502, {"error": "meta_error"})
    assert world.run("remove", line, line).returncode == 1
    assert store.execute("SELECT COUNT(*) FROM credentials WHERE revoked_at IS NULL").fetchone() == (0,)
    assert store.execute("SELECT COUNT(*) FROM enroll_codes WHERE used_at IS NULL AND expires_at > unixepoch()").fetchone() == (0,)


def test_a_box_key_that_still_reads_as_good_stops_the_leaving(world):
    line = make(world)
    world.join(line)
    assert world.run("enroll", line).returncode == 0
    world.faults[r"POST /client/v4/.*/query"] = lambda method, path, body: (200, {"success": True, "result": []}) if ";" in body["sql"] else None
    done = world.run("remove", line, line)
    assert done.returncode == 1 and "box's key" in done.all and world.gateways[line]["overrides"] == "set"


def test_a_gateway_that_is_gone_already_does_not_stop_the_rest(world):
    line = make(world)
    world.join(line)
    del world.gateways[line]
    done = world.run("remove", line, line)
    assert done.returncode == 0, done.all
    assert standing(world) == set() and world.lines()["left"][0]["at_meta"] == "not taken back" and "NOT TAKEN BACK" in done.stdout


def test_an_account_that_shows_nothing_of_the_line_is_no_proof_that_it_is_gone(world):
    """Another account in settings.json would show just that."""
    line = make(world)
    world.join(line)
    gateways, stores, addresses = dict(world.gateways), dict(world.stores), dict(world.addresses)
    for things in (world.gateways, world.stores, world.addresses):
        things.clear()
    done = world.run("remove", line, line)
    assert done.returncode == 1 and "cloudflare_account" in done.all
    assert world.vault and world.lines()["lines"][line]["state"] == "standing"
    world.gateways.update(gateways), world.stores.update(stores), world.addresses.update(addresses)
    assert world.run("remove", line, line).returncode == 0


def test_a_line_without_a_sign_up_leaves_too(world):
    line = make(world)
    done = world.run("remove", line, line)
    assert done.returncode == 0 and standing(world) == set() and world.lines()["left"][0]["at_meta"] == "never joined"


def test_what_stands_on_a_later_page_is_still_found(world):
    line = make(world)
    world.last_page = 1
    done = world.run("remove", line, line)
    assert done.returncode == 0 and world.stores == {} == world.gateways and "NOT TAKEN BACK" not in done.all, done.all
    assert world.addresses == {}   # an address is found by the list alone


def test_status_reads_every_page_for_what_is_on_no_list(world):
    make(world)
    world.last_page = 1
    world.stores["wa-zzzzzzzz"] = "5" * 8 + "-0000-4000-8000-000000000000"
    done = world.run("status")
    assert done.returncode == 1 and "wa-zzzzzzzz  WRONG: it stands at Cloudflare and is on no list" in done.stdout
    assert "it has no" not in done.stdout


# -- status ----------------------------------------------------------------------------------------------


def test_status_writes_down_what_only_the_gateway_knows(world):
    line = make(world)
    mark(world, line)
    world.join(line)
    done = world.run("status")
    row = world.lines()["lines"][line]
    assert done.returncode == 0, done.all
    assert row["account"] == "200000000000002" and row["joined"] == day_of(1798500000)
    assert line in done.stdout and "boxone0001" in done.stdout and "closed" in done.stdout


def test_status_names_what_stands_at_cloudflare_and_is_on_no_list(world):
    make(world)
    world.stores["wa-zzzzzzzz"] = "5" * 8 + "-0000-4000-8000-000000000000"
    done = world.run("status")
    assert done.returncode == 1 and "wa-zzzzzzzz" in done.stdout and "whatsapp-gateway" not in done.stdout


def test_status_and_open_say_what_the_gateways_look_at_meta_found(world):
    line = make(world)
    world.gateways[line].update(health={"checked_at": 1798500000, "fault": "mark_low", "mark": "RED", "card_missing": True})
    world.gateways[line]["door"].update(state="held", why="mark_low")
    done = world.run("status", line)
    for word in ("mark RED", "fault mark_low", "NO CARD", "WRONG: the gateway holds the door itself: mark_low"):
        assert word in done.stdout
    assert done.returncode == 1 and "mark_low" in world.run("open", line).stdout
    world.run("close", line)
    assert world.run("status", line).returncode == 0   # our own hold is no fault


def test_status_says_what_is_wrong_with_a_line(world):
    line = make(world)
    world.gateways[line]["config"]["vars"]["LINE_COMMIT"] = "e" * 40
    done = world.run("status", line)
    assert done.returncode == 1 and "eeeeeeeeeeee" in done.stdout and "no-training mark: NONE" in done.stdout


# -- keys --------------------------------------------------------------------------------------------------


ACTS = {
    "make": ["make", "--box", "boxnew0000", "--contact", "c", "--name", "A Business", "--commit", "COMMIT"], "roll": ["roll", "LINE", "--commit", "COMMIT"],
    "mark": ["mark", "LINE", "--by", "x", "--day", day(), "--how", "plan"], "ticket": ["ticket", "LINE"], "enroll": ["enroll", "LINE"], "status": ["status"], "close": ["close", "LINE"], "close all": ["close", "--all"],
    "open": ["open", "LINE"], "remove": ["remove", "LINE", "LINE"]}


def test_whatever_the_program_says_goes_through_one_sieve(capsys):
    wa_line = program()
    wa_line.say("before " + wa_line.hide("made-up-key-0123456789") + " after")
    assert capsys.readouterr().out == "before (a key) after\n"
    assert "0123456789" not in wa_line.foreign("half of one: up-key-0123456789abcdefgh")


def test_a_fault_of_the_program_itself_shows_its_place_and_not_its_words(capsys, monkeypatch):
    wa_line = program()
    monkeypatch.setattr(wa_line, "read_settings", lambda: {}["made-up-key-0123456789"])
    assert wa_line.main(["status"]) == 1
    said = capsys.readouterr()
    assert "fault in this program itself (KeyError, line" in said.err and "0123456789" not in said.out + said.err


@pytest.mark.parametrize("status", [200, 500])
@pytest.mark.parametrize("act", ACTS)
def test_no_key_is_printed_even_when_every_answer_says_it_back(world, act, status):
    """A server that repeats the request in its error, key and all, one address at a time."""
    line = make(world)
    mark(world, line)
    args = [{"LINE": line, "COMMIT": world.commits[1]}.get(arg, arg) for arg in ACTS[act]]
    for place in (r"[A-Z]+ /client/v4/.*", r"[A-Z]+ /api/v3/.*", r"[A-Z]+ /(v1|healthz|meta)\b.*", r"POST /wrangler"):
        held = []

        def parrot(method, path, body, held=held):
            keys = sorted(world.secrets())
            text = f"{method} {path} {body} " + " ".join(keys)
            held.extend(keys)
            return status, {"success": status == 200, "error": text, "message": text, "errors": [{"code": 1, "message": text}], "result": text}
        world.faults = {place: parrot}
        done = world.run(*args)
        for key in {*world.secrets(), *held}:
            assert key not in done.all
            assert key[:16] not in done.all
        assert "Traceback" not in done.all
        no_key_in(world, (world.folder / "lines.json").read_text())


def test_a_redirect_is_never_followed_with_a_key_in_hand(world):
    line = make(world)
    world.faults[r"GET /v1/admin/line"] = (302, f"http://127.0.0.1:{world.port}/elsewhere")
    done = world.run("close", line)
    assert done.returncode == 1 and "/elsewhere" not in [path for _, _, path in world.calls]


def test_nobody_answers(world):
    line = make(world)
    world.faults[r"[A-Z]+ /v1/.*"] = (0, "")
    done = world.run("close", line)
    assert done.returncode == 1 and "NOT CONFIRMED" in done.stdout and "did not answer" in done.stdout


def test_the_program_says_at_its_top_which_keys_it_opens(world):
    top = PROGRAM.read_text().split('"""')[1]
    for path in KEY_FILES:
        assert f"~/.config/citadel-mayor/{path}" in top
    assert "INFISICAL_TOKEN" in top and top.strip() in world.run("--help", vault=None).stdout
    assert "every customer signs up again" in top


@pytest.mark.parametrize("act, opened", [
    ("mark", set()), ("ticket", set()), ("enroll", {"cloudflare/api-token"}), ("close", set()), ("open", set()), ("status", {"cloudflare/api-token"}), ("roll", {"cloudflare/api-token"}),
    ("remove", {"cloudflare/api-token"}), ("make", KEY_FILES)])
def test_each_act_opens_only_the_keys_it_needs(world, act, opened):
    line = make(world)
    mark(world, line)
    done = world.run(*[{"LINE": line, "COMMIT": world.commits[1]}.get(arg, arg) for arg in ACTS[act]])
    assert done.returncode == 0, done.all
    assert done.opened == opened


def test_a_key_file_others_can_read_is_refused(world):
    (world.home / ".config/citadel-mayor/cloudflare/api-token").chmod(0o644)
    done = world.run("make", "--box", "boxzero000", "--contact", "c", "--name", "A Business", "--commit", world.commits[0])
    assert done.returncode == 1 and "only you" in done.all and not world.stores


def test_without_the_vaults_sign_in_nothing_begins(world):
    line = make(world)
    calls = len(world.calls)
    assert world.run("remove", line, line, vault=None).returncode == 1 and len(world.calls) == calls


# -- the Dynasty number's own gateway ------------------------------------------------------------------------


def program():
    spec = importlib.util.spec_from_file_location("wa_line", PROGRAM)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


@pytest.mark.parametrize("spoil", [
    lambda row: ("whatsapp-gateway", row), lambda row: ("whatsapp", {**row, "address": "https://whatsapp.lines.example"}), lambda row: ("wa-aaaaaaaa", {**row, "address": "https://whatsapp.lines.example"}),
    lambda row: ("wa-aaaaaaaa", {**row, "address": "https://wa-aaaaaaaa.elsewhere.example"})])
@pytest.mark.parametrize("args", [["close", "--all"], ["roll", "--all", "--commit", "COMMIT"], ["remove", "NAME", "NAME"], ["status"]])
def test_a_list_that_names_another_gateway_stops_every_act(world, spoil, args):
    line = make(world)

    def change(data):
        key, row = spoil(dict(data["lines"][line]))
        data["lines"][key] = row
        change.name = key
    world.edit(change)
    calls = len(world.calls)
    done = world.run(*[{"COMMIT": world.commits[1], "NAME": change.name}.get(arg, arg) for arg in args])
    assert done.returncode in (1, 2) and len(world.calls) == calls


@pytest.mark.parametrize("method, path", [
    ("DELETE", "/workers/scripts/whatsapp-gateway?force=true"), ("PUT", "/workers/scripts/whatsapp-gateway/secrets"),
    ("DELETE", "/workers/scripts/wa-aaaaaaaa/../whatsapp-gateway"), ("POST", "/d1/database/99999999-0000-0000-0000-000000000000/query"), ("DELETE", "/d1/database/99999999-0000-0000-0000-000000000000"),
    ("DELETE", "/workers/domains/" + "d" * 32), ("POST", "/workers/domains")])
def test_nothing_but_a_line_can_be_changed_at_cloudflare(world, method, path):
    wa_line = program()
    wa_line.outside = lambda request: pytest.fail("it went out")
    cloudflare = wa_line.Cloudflare({"cloudflare_account": "a"}, "made-up")
    # It has seen the whole account, the Dynasty number's store and address with it.
    cloudflare.all = lambda path: [
        {"id": "d" * 32, "hostname": "whatsapp.lines.example", "name": "whatsapp-gateway", "uuid": "99999999-0000-0000-0000-000000000000"},
        {"id": "e" * 32, "hostname": "wa-aaaaaaaa.lines.example", "name": "wa-aaaaaaaa", "uuid": "11111111-0000-0000-0000-000000000000"}]
    cloudflare.stores(), cloudflare.addresses("lines.example")
    assert cloudflare.found == {"/d1/database/11111111-0000-0000-0000-000000000000", "/workers/domains/" + "e" * 32}
    with pytest.raises(wa_line.Stop):
        cloudflare.ask(method, path)


@pytest.mark.parametrize("mode", [0o644, 0o640])
def test_a_list_that_others_can_read_is_refused(world, mode):
    make(world)
    (world.folder / "lines.json").chmod(mode)
    done = world.run("status")
    assert done.returncode == 1 and "600" in done.all


@pytest.mark.parametrize("missing", ["cloudflare_account", "vault_folder", "pnpm"])
def test_settings_that_are_not_whole_stop_every_act(world, missing):
    del world.settings[missing]
    world.write_settings()
    done = world.run("make", "--box", "boxzero000", "--contact", "c", "--name", "A Business", "--commit", world.commits[0])
    assert done.returncode == 1 and missing in done.all and not world.calls
