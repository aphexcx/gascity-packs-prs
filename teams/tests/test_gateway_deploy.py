"""teams/ops/gateway-deploy.py against stand-ins for Cloudflare, GitHub, the gateway and wrangler (gateway_deploy_world.py).

World.run looks after each run for any six signs in a row of the key, in all that was printed and in every file that is left.
"""
import ast
import fcntl
import importlib.util
import json
from pathlib import Path
import re
import signal
import subprocess
import sys
import threading
import time

import pytest

HERE = Path(__file__).resolve().parent
_spec = importlib.util.spec_from_file_location("gateway_deploy_world", HERE / "gateway_deploy_world.py")
gw = importlib.util.module_from_spec(_spec)
sys.modules["gateway_deploy_world"] = gw
_spec.loader.exec_module(gw)

TOKEN, WELL, BINDINGS = gw.TOKEN, gw.WELL, gw.BINDINGS
UNCHANGED = "NOW: Nothing was changed."
BACK_CALL = "POST /deployments"


@pytest.fixture(scope="session")
def template(tmp_path_factory):
    return gw.make_template(tmp_path_factory.mktemp("template"))


@pytest.fixture
def world(tmp_path, template):
    made = gw.World(tmp_path, template)
    yield made
    made.close()


def stopped_before_anything(world, run, *words):
    """It stopped, nothing was uploaded, Cloudflare was asked for no change, and the first version is live."""
    assert run.code == 1 and UNCHANGED in run.all, run.all
    assert world.uploads() == world.changes() == [] and world.live == next(iter(world.versions))
    for word in words:
        assert word in run.all, run.all


def ill(**answers):
    return {**WELL, **{{"health": "healthz"}.get(name, name): answer for name, answer in answers.items()}}


def health(**more):
    return 200, {**WELL["healthz"][1], **more}


# --- the plan -----------------------------------------------------------------------------------------------


def test_the_plan_says_what_is_live_and_what_would_change_and_changes_nothing(world):
    for words in (["teams"], ["teams", "plan"]):
        run = world.run(*words)
        assert run.code == 0, run.all
        assert f"LIVE: version {world.live}, made 2026-12-13 19:44Z, commit {world.first[:12]}: teams/gateway: the first gateway (#1)." in run.out
        assert f"MAIN: commit {world.head[:12]}: teams: one command ends one key (#2)." in run.out
        assert re.search(r"WHAT CHANGES, by title:\n  [0-9a-f]{7,} teams: one command ends one key \(#2\)\n", run.out)
        assert "Nothing is done yet" in run.out and run.out.rstrip().splitlines()[-2].endswith("gateway-deploy.py teams live")
        assert run.out.rstrip().endswith("gateway-deploy.py teams back")
        assert run.opened == ["cloudflare/api-token"] and world.uploads() == world.changes() == world.log() == []


def test_the_key_goes_to_no_child_of_a_plan(world):
    world.run("teams")
    (build,) = world.tool_runs()
    assert "--dry-run" in build["argv"] and TOKEN not in json.dumps(build) and "CLOUDFLARE_API_TOKEN" not in build["env"]


def test_nothing_to_do_when_the_code_is_the_same(world):
    assert world.deploy().code == 0
    world.merge("docs alone (#3)", {"README.md": "other words\n"})
    run = world.run("teams")
    assert run.code == 0 and "NOTHING TO DO: there is nothing to deploy: the code that is live is main's." in run.out and "Do it:" not in run.out
    again = world.deploy()
    assert again.code == 1 and "there is nothing to deploy" in again.err and len(world.uploads()) == 1


@pytest.mark.parametrize("words", [["whatsapp"], [], ["teams", "deploy"], ["teams", "live", "0" * 40], ["teams", "live", "--strict"], ["teams", "--token", "x"], ["Teams"],
                                   ["teams", "li"], ["../teams"], ["teams", "live", "back"]])
def test_it_takes_the_name_and_one_word_and_nothing_else(world, words):
    run = world.run(*words)
    assert run.code == 2 and run.opened == run.started == world.calls == world.log() == []


# --- a deploy -------------------------------------------------------------------------------------------------


def test_a_deploy(world):
    before = world.live
    run = world.deploy()
    assert run.code == 0, run.all
    assert world.versions[world.live]["tag"] == world.head and world.live != before and world.changes() == []
    assert f"DONE: commit {world.head[:12]} is live as version {world.live}." in run.out and "gateway-deploy.py teams back" in run.out
    assert run.opened == ["cloudflare/api-token"]
    begin, done = world.log()
    ends = f"commit={world.head} before={before} after=%s by=made-up/worker-1"
    look = " look=1798550000:401,401,401,404,404"
    assert re.fullmatch(r"20\d\d-\d\d-\d\dT\d\d:\d\d:\d\dZ teams live BEGIN " + ends % "-" + look, begin)
    assert done.split(" ", 1)[1] == f"teams live DONE {ends % world.live}"


def test_what_the_tool_gets(world):
    world.env.update(CLOUDFLARE_API_BASE_URL="http://127.0.0.1:9", NODE_OPTIONS="--require x", WRANGLER_LOG="debug")
    world.deploy()
    (build, upload) = world.tool_runs()
    script = str(world.tool / "node_modules/wrangler/bin/wrangler.js")
    assert build["env"]["HOME"] != upload["env"]["HOME"]
    assert build["argv"] == [script, "deploy", "--config", "wrangler.toml", "--dry-run", "--outdir", "built"]
    where = upload["argv"].index("--outdir")
    assert upload["argv"][where + 1].startswith(str(world.folder / "run."))
    del upload["argv"][where:where + 2]
    assert upload["argv"] == [script, "deploy", "--config", "wrangler.toml", "--no-bundle", "--strict", "--tag", world.head, "--message", f"gateway-deploy {world.head[:12]}"]
    more = {"CLOUDFLARE_API_TOKEN": TOKEN, "CLOUDFLARE_ACCOUNT_ID": gw.ACCOUNT}
    assert {name: value for name, value in upload["env"].items() if name in more} == more
    for run in (build, upload):
        names = set(run["env"]) - {"__CF_USER_TEXT_ENCODING", "PWD", "SHLVL", "_", "LC_CTYPE"} - set(more)
        assert names == {"PATH", "HOME", "TMPDIR", "LANG", "CI", "NO_COLOR", "WRANGLER_SEND_METRICS", "WRANGLER_WRITE_LOGS", "WRANGLER_HIDE_BANNER"}
        assert run["env"]["WRANGLER_WRITE_LOGS"] == "false" and run["env"]["HOME"].startswith(str(world.folder / "run."))
    assert TOKEN not in json.dumps([build, upload["argv"], upload["toml"], upload["files"]])


def test_what_is_built_is_the_code_and_its_settings_with_two_lines_more(world):
    world.merge("more files (#3)", {".env": "CLOUDFLARE_API_BASE_URL=http://127.0.0.1:9\n", ".dev.vars": "X=1\n", "wrangler.jsonc": "{}\n", "src/more.ts": "export {};\n"})
    assert world.deploy().code == 0
    build, upload = world.tool_runs()
    assert build["files"] == ["./package.json", "./src/index.ts", "./src/more.ts", "./tsconfig.json", "./wrangler.toml"] and upload["files"] == ["./index.js", "./wrangler.toml"]
    more = ['routes = [{ pattern = "teams.dynasty.computer", custom_domain = true }]', f'database_id = "{gw.DATABASE}"']
    for run, lines in ((build, more), (upload, ['main = "index.js"', *more])):
        assert [line for line in run["toml"].splitlines() if line not in gw.FILES["wrangler.toml"].splitlines()] == lines


@pytest.mark.parametrize("does", ["", "meddles"])
def test_the_bytes_that_were_built_without_the_key_go_up_and_nothing_is_built_where_the_key_is(world, does):
    world.tool_does(build=does)
    assert world.deploy().code == 0
    built, sent = world.bytes()
    assert built["key"] is False and sent["sent"] == built["built"] and built["built"].startswith("// built ")
    assert world.uploads()[0]["argv"].count("--no-bundle") == 1 and "meddled" not in world.uploads()[0]["toml"]


def test_a_gateway_that_builds_into_more_than_one_file(world):
    world.tool_does(build="two files")
    stopped_before_anything(world, world.deploy(), "builds into more than the one file that this program brings: more.wasm")


def test_only_the_head_of_main_at_github_is_deployed(world):
    gw.git(world.repository, "checkout", "-q", "-b", "a-branch")
    branch = world.home / "github/teams/gateway/src/index.ts"
    branch.write_text("not merged\n")
    gw.git(world.repository, "commit", "-q", "-a", "-m", "not merged (#9)")
    gw.git(world.repository, "checkout", "-q", "main")
    branch.write_text("only in a folder\n")
    run = world.deploy()
    assert run.code == 0 and "not merged" not in run.all and world.versions[world.live]["tag"] == world.head
    assert world.uploads()[0]["argv"][-1] == f"gateway-deploy {world.head[:12]}"


def test_the_addresses_are_the_real_ones():
    text = gw.PROGRAM.read_text()
    assert 'REPOSITORY = "https://github.com/aphexcx/gascity-packs-prs.git"' in text and 'CLOUDFLARE = "https://api.cloudflare.com/client/v4"' in text
    assert re.findall(r'"([\w.-]+\.computer)"', text) == [gw.HOST]


# --- what stands in the way ---------------------------------------------------------------------------------------


@pytest.mark.parametrize("name, text, words", [
    ("wrangler.toml", gw.FILES["wrangler.toml"].replace('"on"', '"off"'), "the settings of the Worker"),
    ("package.json", "{}\n", "the packages"), ("pnpm-lock.yaml", "lock: 2\n", "the packages"), ("pnpm-workspace.yaml", "x: 1\n", "the packages"),
    ("tsconfig.json", '{"x": 1}\n', "how the code is built"), ("migrations/0002_more.sql", "-- two\n", "the database's form"), ("migrations/0001_init.sql", None, "the database's form")])
def test_more_than_code_has_changed(world, name, text, words):
    world.merge("more than code (#3)", {name: text})
    for act in ("plan", "live"):
        stopped_before_anything(world, world.run("teams", act), "A person looks first at", f"teams/gateway/{name}: {words}")
    assert world.tool_runs() == []


def test_a_change_that_was_deployed_does_not_stand_in_the_way(world):
    world.merge("a migration (#3)", {"migrations/0002_more.sql": "-- two\n"})
    world.versions[world.live]["tag"] = world.head   # a person deployed it with its migration
    world.merge("code again (#4)", {"src/index.ts": "4\n"})
    run = world.deploy()
    assert run.code == 0 and "code again (#4)" in run.out and "a migration (#3)" not in run.out


def test_what_a_person_has_looked_at_does_not_stand_in_the_way(world):
    one = world.merge("a migration, and code (#3)", {"migrations/0002_more.sql": "-- two\n", "src/index.ts": "3\n"})
    stopped_before_anything(world, world.deploy(), "migrations/0002_more.sql")
    world.settings["teams"]["looked_at"] = one
    world.save_settings()
    two = world.merge("another one (#4)", {"migrations/0003_more.sql": "-- three\n"})
    run = world.deploy()
    stopped_before_anything(world, run, "migrations/0003_more.sql")
    assert "0002" not in run.all
    for looked_at in ("f" * 40, world.first):   # not on main, or older than what is live: it says nothing
        world.settings["teams"]["looked_at"] = looked_at
        world.save_settings()
        assert "migrations/0002_more.sql" in world.deploy().all
    world.settings["teams"]["looked_at"] = two
    world.save_settings()
    assert world.deploy().code == 0
    world.settings["teams"]["looked_at"] = one   # older than what is live now: what lies between the two is live already
    world.save_settings()
    world.merge("code alone (#5)", {"src/index.ts": "5\n"})
    assert world.deploy().code == 0


@pytest.mark.parametrize("change, words", [
    (lambda w: (w.settings["teams"].update(first_version=""), w.save_settings()), "made 2026-12-13 19:44Z, has no tag of this program"),
    (lambda w: setattr(w, "live", w.version(tag=None, made=gw.FIRST_DAY + "T21:00:00Z")), "it is not known which commit is live"),   # another one of the same day
    (lambda w: setattr(w, "live", w.version(tag="by hand", made=gw.FIRST_DAY + "T21:00:00Z")), "it is not known which commit is live"),
    (lambda w: w.versions[w.live].update(tag="by hand", made="2026-12-20T10:00:00Z"), None),   # the settings name this very version
    (lambda w: w.versions[w.live].update(tag="e" * 40), "is not in main's history"),
    (lambda w: w.versions[w.live].update(bindings=[{**BINDINGS[0], "id": gw.DATABASE.replace("b", "c")}]), "another database than the one that the live gateway uses"),
    (lambda w: w.versions[w.live].update(bindings=[{**BINDINGS[0], "name": "OTHER"}]), "another database than the one that the live gateway uses"),
])
def test_the_live_version_must_be_known(world, change, words):
    change(world)
    if words:
        there = world.live
        for run in (world.deploy(), world.run("teams")):
            assert run.code == 1 and words in run.all and (there in run.all or "no tag" not in words) and UNCHANGED in run.all and world.uploads() == world.changes() == [] and world.live == there, run.all
    else:
        assert world.deploy().code == 0


@pytest.mark.parametrize("versions", [[], [("live", 50), ("live", 50)], [("live", 100), ("live", 0)], [("live", 90)], [("../x", 100)], [(None, 100)]])
def test_cloudflare_must_name_one_version(world, versions):
    rows = [{"version_id": world.live if name == "live" else name, "percentage": part} for name, part in versions]
    world.faults = {"GET /deployments": (200, {"success": True, "result": {"deployments": [{"versions": rows}]}})}
    stopped_before_anything(world, world.deploy(), "Cloudflare does not say clearly which one version")


@pytest.mark.parametrize("answer", [(500, {}), (0, ""), (200, "no json"), (200, {"success": False}), (200, {"success": True, "result": []}), (200, {"success": True, "result": {}}),
                                    (403, {"success": False, "errors": [{"code": 10000, "message": f"bad key {TOKEN}\x1b[2J"}]})])
def test_an_answer_of_cloudflare_that_is_none(world, answer):
    world.faults = {"GET /deployments": answer}
    stopped_before_anything(world, world.deploy(), "Cloudflare")


@pytest.mark.parametrize("status", [301, 302, 303, 307, 308])
@pytest.mark.parametrize("call, words", [("GET /deployments", "Cloudflare refused GET /deployments (HTTP "), ("GET /healthz", "the gateway does not say that it is well (HTTP ")])
def test_a_redirect_is_not_followed(world, call, words, status):
    world.faults = {call: (status, f"http://127.0.0.1:{world.port}/elsewhere")}
    stopped_before_anything(world, world.deploy(), f"{words}{status}")
    assert not any("elsewhere" in made for made in world.calls)


@pytest.mark.parametrize("change", [
    lambda w: (w.tool / "node_modules/wrangler/bin/wrangler.js").write_text("// another\n"), lambda w: (w.tool / "node_modules/more.js").write_text(""),
    lambda w: (w.tool / "node").write_text((w.tool / "node").read_text() + "\n"), lambda w: (w.tool / "node_modules/.bin/wrangler").unlink(),
    lambda w: (w.tool / "node_modules/wrangler").rename(w.tool / "node_modules/wrangled")])
def test_a_tool_with_another_sum_gets_nothing(world, change):
    change(world)
    stopped_before_anything(world, world.deploy())
    assert world.tool_runs() == []


def test_the_first_plan_names_the_sum_also_when_there_is_nothing_to_deploy(world):
    world.versions[world.live]["tag"], world.settings["tool_sum"] = world.head, ""
    world.save_settings()
    run = world.run("teams")
    assert run.code == 1 and f"Its sum is {world.sum()}." in run.all


def test_the_sum_that_was_found_is_named_and_a_link_out_of_the_packages_is_refused(world):
    (world.tool / "node_modules/more.js").write_text("")
    assert f"Its sum is {world.sum()}." in world.run("teams").all
    (world.tool / "node_modules/away").symlink_to(world.home)
    stopped_before_anything(world, world.deploy(), "leads out of it")


def test_a_gateway_that_does_not_build(world):
    world.tool_does(build="fails")
    stopped_before_anything(world, world.deploy(), "main's gateway does not build: Build failed: src/index.ts:1: a fault")


@pytest.mark.parametrize("text", ["name = 'x'\n", 'routes = ["x"]\n' + gw.FILES["wrangler.toml"],
                                  gw.FILES["wrangler.toml"].replace('_name = "teams-gateway"', '_name = "teams-gateway"\ndatabase_id = "x"'), "[", "",
                                  gw.FILES["wrangler.toml"] + '\n[[d1_databases]]\nbinding = "MORE"\ndatabase_name = "teams-gateway"\n',
                                  gw.FILES["wrangler.toml"] + '\n[build]\ncommand = "x"\n', gw.FILES["wrangler.toml"].replace("main =", "main  =")])
def test_a_wrangler_toml_of_another_form(world, text):
    world.versions[world.live]["tag"] = world.merge("another form (#3)", {"wrangler.toml": text})
    world.merge("code (#4)", {"src/index.ts": "4\n"})
    stopped_before_anything(world, world.deploy(), "has not the form that this program knows")


ILL = {
    "not ok": ill(health=health(ok=False)), "a fault": ill(health=(500, {})), "no json": ill(health=(200, "<html>")), "no answer": ill(health=(0, "")),
    "no time": ill(health=(200, {"ok": True})), "an open route": ill(**{"GET /v1/status": 200}), "a route that fails": ill(**{"GET /v1/inbox": 500})}


@pytest.mark.parametrize("answers", ILL.values(), ids=ILL)
def test_a_gateway_that_is_not_well_before_is_left_alone(world, answers):
    world.versions[world.live]["answers"] = answers
    stopped_before_anything(world, world.deploy(), "the gateway")


# --- the look after it, and the way back by itself ------------------------------------------------------------------------

BAD_AFTER = {
    **{name: {"answers": answers} for name, answers in ILL.items()},
    "an older notification": {"answers": ill(health=health(last_notification_at=1798549999))},
    "an empty database": {"answers": ill(health=health(last_notification_at=None))},
    "a route that went": {"answers": ill(**{"GET /v1/admin/cities": 404})},
    "the key's secret went": {"bindings": BINDINGS[:3]},
    "another database": {"bindings": [{**BINDINGS[0], "id": gw.DATABASE.replace("b", "c")}, *BINDINGS[1:]]},
    "another value": {"bindings": [*BINDINGS[:2], {**BINDINGS[2], "text": "off"}, BINDINGS[3]]},
    "another object": {"bindings": [BINDINGS[0], {**BINDINGS[1], "class_name": "Other"}, *BINDINGS[2:]]}}


@pytest.mark.parametrize("brings", BAD_AFTER.values(), ids=BAD_AFTER)
def test_a_bad_look_goes_back_by_itself(world, brings):
    before = world.live
    world.next.update(brings)
    run = world.deploy()
    assert run.code == 1 and world.live == before and len(world.changes()) == 1, run.all
    assert "A BAD LOOK: " in run.out and "DONE" not in run.all
    assert f"NOW: It went back: version {before} is live again, and the gateway answers as it should." in run.err
    assert world.ends() == ["BEGIN", "BAD_LOOK", "WENT_BACK"] and f"before={before} after={list(world.versions)[1]}" in world.log()[2]
    assert world.looks[-1] == before   # it looked again
    plan = world.run("teams").all
    assert "This very code was deployed before, as commit " in plan


def test_a_way_back_that_is_broken_off_keeps_the_reason(world):
    before = world.live
    world.next["answers"] = ILL["not ok"]
    world.faults = {"GET /healthz": lambda: world.running.send_signal(signal.SIGINT) or time.sleep(0.2) if len(world.versions) > 1 and world.live == before else None}
    run = world.deploy()
    assert run.code == 1 and world.live == before and "A BAD LOOK: the gateway does not say that it is well" in run.out and "NOW: The act had begun" in run.err
    assert world.ends() == ["BEGIN", "BAD_LOOK"] and "does not say that it is well" in world.log()[1]
    world.faults = {}
    plan = world.run("teams")
    assert plan.code == 0 and "was cut off in the middle, on its way back after a bad look. Now the version from before it is live." in plan.out
    assert "This very code was deployed before, as commit " in plan.out


def test_a_bad_look_or_two_in_between_is_no_bad_look(world):
    world.watch = 2
    spoiled = iter([None, None, (500, {}), (0, "")])
    world.faults = {"GET /healthz": lambda: next(spoiled, None)}
    run = world.deploy()
    assert run.code == 0 and world.changes() == [] and world.versions[world.live]["tag"] == world.head, run.all
    assert re.search(r"Not all the time: 2 of \d+ looks were bad, the last one: the gateway did not answer", run.out) and "2 of" in world.log()[1]


def test_more_bad_looks_than_good_ones_are_a_bad_look(world):
    """Two bad ones and a good one, over and over: never three in a row."""
    before, turn = world.live, []

    def spoiled():
        turn.append(1)
        return (500, {}) if len(world.versions) > 1 and world.live != before and len(turn) % 3 else None
    world.watch, world.faults = 0.8, {"GET /healthz": spoiled}
    run = world.deploy()
    assert run.code == 1 and world.live == before and re.search(r"\d+ of \d+ looks were bad", run.err) and world.ends() == ["BEGIN", "BAD_LOOK", "WENT_BACK"], run.all


def test_it_looks_for_the_whole_time(world):
    world.watch = 0.6
    begin = time.monotonic()

    def later():
        return (500, {}) if time.monotonic() > begin + 60 or world.looks.count(world.live) > 20 and world.versions[world.live]["tag"] else None
    world.faults = {"GET /healthz": later}
    run = world.deploy()
    assert run.code == 1 and world.ends() == ["BEGIN", "BAD_LOOK", "WENT_BACK"], run.all


def test_without_a_notification_before_none_is_missed(world):
    for row in (world.versions[world.live], world.next):
        row["answers"] = ill(health=health(last_notification_at=None))
    assert world.deploy().code == 0


def test_a_way_back_that_is_refused(world):
    world.next["answers"] = ILL["not ok"]
    world.faults = {BACK_CALL: (400, {"success": False, "errors": [{"code": 10220, "message": "The following secrets have changed: ADMIN_TOKEN"}]})}
    run = world.deploy()
    assert run.code == 1 and world.ends() == ["BEGIN", "BAD_LOOK", "NOT_BACK"] and world.versions[world.live]["tag"] == world.head
    assert "The way back did not end well either: Cloudflare refused POST /deployments (HTTP 400, 10220) The following secrets have changed: ADMIN_TOKEN" in run.all
    assert "NOW: The gateway needs a person now." in run.err


def test_a_way_back_that_is_accepted_and_not_carried_out(world):
    """Cloudflare says yes to the way back and goes on with the ill version. Then the plan names it, and `back` goes as soon as it can."""
    before = world.live
    world.next["answers"] = ILL["not ok"]
    world.faults = {BACK_CALL: (200, {"success": True, "result": {"id": "made-up"}})}
    run = world.deploy()
    bad = world.live
    assert run.code == 1 and "NOW: The gateway needs a person now." in run.err and world.ends() == ["BEGIN", "BAD_LOOK", "NOT_BACK"] and bad != before
    plan = world.run("teams")
    assert plan.code == 1 and "was bad, and its version is still live" in plan.err and "gateway-deploy.py teams back" in plan.err and "NOTHING TO DO" not in plan.all
    world.faults = {}
    assert world.run("teams", "back").code == 0 and world.live == before


def test_a_plan_finds_nothing_to_deploy_and_the_look_after_that_commit_was_bad(world):
    before = world.live
    world.next["answers"] = ILL["not ok"]
    world.deploy()
    assert world.live == before and world.ends()[-1] == "WENT_BACK"
    world.live = list(world.versions)[1]   # by another hand
    plan = world.run("teams")
    assert plan.code == 1 and "the last look after this very code was bad" in plan.err and "NOTHING TO DO" not in plan.all


def test_a_plan_remembers_a_bad_look_until_the_gateways_code_has_changed(world):
    """Main moves many times a day, and most of it is not the gateway. The same ill code is not offered again as if nothing had been."""
    world.next["answers"] = ILL["not ok"]
    world.deploy()
    ill = world.head
    world.merge("a page (#3)", {"README.md": "x\n"})
    plan = world.run("teams")
    assert plan.code == 0 and f"This very code was deployed before, as commit {ill[:12]}, and the look after it was bad at" in plan.out
    world.live = list(world.versions)[1]   # by another hand
    plan = world.run("teams")
    assert plan.code == 1 and "the last look after this very code was bad" in plan.err and "NOTHING TO DO" not in plan.all
    assert "gateway-deploy.py teams back" in plan.err
    assert world.run("teams", "back").code == 0 and world.live == list(world.versions)[0]   # it is the version of our last deploy


def test_a_plan_does_not_name_the_way_back_from_a_version_of_another_hand(world):
    """A person deployed the same code by hand, and it may be well. `back` would refuse, and nobody is sent away from it."""
    world.next["answers"] = ILL["not ok"]
    world.deploy()
    world.live = world.version(tag=None)
    world.settings["teams"].update(first_version=world.live, first_commit=world.head)
    world.save_settings()
    plan = world.run("teams")
    assert plan.code == 1 and "the last look after this very code was bad" in plan.err and "Another hand made this version live" in plan.err and "NEXT:" not in plan.err


@pytest.mark.parametrize("mend", [{"src/index.ts": "4\n"}, {"pnpm-lock.yaml": "other\n"}], ids=["the code", "the packages"])
def test_a_plan_after_the_mend_does_not_speak_of_the_bad_look(world, mend):
    world.next["answers"] = ILL["not ok"]
    world.deploy()
    world.settings["teams"]["looked_at"] = world.merge("the mend (#4)", mend)
    world.save_settings()
    assert "was bad" not in world.run("teams").all


def test_a_way_back_whose_answer_was_lost(world):
    before = world.live
    world.next["answers"] = ILL["not ok"]

    def lost():
        world.live = before
        return 0, ""
    world.faults = {BACK_CALL: lost}
    assert "It went back" in world.deploy().err and world.ends() == ["BEGIN", "BAD_LOOK", "WENT_BACK"]


def test_a_gateway_that_stays_ill_after_the_way_back(world):
    world.next["answers"] = ILL["not ok"]
    world.faults = {"GET /healthz": lambda: (500, {}) if len(world.versions) > 1 else None}
    run = world.deploy()
    assert run.code == 1 and world.ends() == ["BEGIN", "BAD_LOOK", "NOT_BACK"] and "The gateway needs a person now" in run.err
    world.faults = {}
    world.tool_does(upload="fails")
    for _ in range(2):   # also when a later run brought nothing
        assert "This very code was deployed before, as commit " in world.run("teams").out
        assert world.deploy().code == 1 and world.ends()[-1] == "NOT_KNOWN"


# --- the upload does not end as it should --------------------------------------------------------------------------------------


@pytest.mark.parametrize("does", ["fails", "aborts"])
def test_an_upload_that_brought_nothing(world, does):
    before = world.live
    world.tool_does(upload=does)
    run = world.deploy()
    assert run.code == 1 and world.live == before and world.changes() == [] and world.ends() == ["BEGIN", "NOT_KNOWN"], run.all
    assert f"Then: Cloudflare names the version from before, {before}." in run.err and "code: 10000" in run.err and "somebody0elses" not in run.all + "".join(world.log())
    assert "NOW: It is not known whether the new version came, or still comes." in run.err
    plan = world.run("teams")
    assert plan.code == 0 and "had no clear end. Now the version from before it is live." in plan.out and "Do it: " in plan.out


@pytest.mark.parametrize("act", ["live", "back"])
@pytest.mark.parametrize("silent", [False, True])
def test_an_upload_that_comes_when_nobody_waits_any_more_is_never_nothing_to_do(world, act, silent):
    """Both outside reads: Cloudflare took it, and named the version from before for the whole wait, or fell silent in the middle."""
    before = world.live
    world.next["answers"] = ILL["not ok"]
    world.tool_does(upload="fails")
    looks = iter([None, (0, ""), (0, "")])
    world.faults = {"GET /deployments": lambda: next(looks, None) if silent and world.uploads() else None}
    assert world.deploy().code == 1 and world.ends() == ["BEGIN", "NOT_KNOWN"]
    world.faults = {}
    world.live = world.version(tag=world.head, **world.next)
    plan = world.run("teams")
    assert plan.code == 1 and "NOTHING TO DO" not in plan.all and "has no good end" in plan.err and plan.all.endswith("teams live")
    run = world.run("teams", act)
    assert world.live == before and run.code == (act == "live") and world.ends()[-1] == ("WENT_BACK" if act == "live" else "DONE"), run.all


@pytest.mark.parametrize("does", ["fails late", "late", "hangs"])
def test_an_upload_that_came_although_the_tool_did_not_say_so(world, does):
    world.tool_does(upload=does)
    if does == "hangs":
        world.limit = 4
    world.pause = 0.2
    run = world.deploy()
    assert run.code == 0 and world.versions[world.live]["tag"] == world.head and "The tool did not say so: " in run.out, run.all
    assert world.ends() == ["BEGIN", "DONE"]


def stranded(world, way):
    """An ill version is live, and the look after it never came to its end: the ways that the self-review found."""
    world.next["answers"] = ILL["not ok"]
    if way == "cloudflare lost its answers":
        world.faults = {"GET /deployments": lambda: (500, {}) if len(world.versions) > 1 else None}
    elif way == "the way back was refused":
        world.faults = {BACK_CALL: (400, {"success": False, "errors": []})}
    else:
        world.faults = {"GET /healthz": lambda: world.running.send_signal(signal.SIGTERM) or time.sleep(0.2) if len(world.versions) > 1 else None}
    run = world.deploy()
    assert run.code == 1 and world.versions[world.live]["tag"] == world.head, run.all
    world.faults = {}
    return run


WAYS = ["cloudflare lost its answers", "the way back was refused", "it was broken off"]


@pytest.mark.parametrize("way", WAYS)
def test_a_look_that_never_ended_is_never_nothing_to_do(world, way):
    before = world.live
    stranded(world, way)
    plan = world.run("teams")
    assert plan.code == 1 and "NOTHING TO DO" not in plan.all
    if way == "the way back was refused":   # it was looked at, and it was bad
        assert "was bad, and its version is still live. The log says: the gateway does not say that it is well (HTTP 200). Then: Cloudflare refused POST /deployments" in plan.err
        assert "Nobody has looked" not in plan.err and plan.all.endswith("gateway-deploy.py teams back")
    else:
        assert "the gateway is not well: the gateway does not say that it is well" in plan.err and plan.all.endswith("gateway-deploy.py teams live")
        assert "`teams back` goes back at once" in plan.err
    run = world.deploy()
    assert run.code == 1 and world.live == before and world.ends()[-3:] == ["BEGIN", "BAD_LOOK", "WENT_BACK"] and len(world.uploads()) == 1, run.all
    assert "It is made up now, and nothing new is uploaded" in run.out


@pytest.mark.parametrize("way", WAYS)
def test_a_look_that_is_made_up_and_is_good(world, way):
    stranded(world, way)
    deployed = world.live
    world.versions[deployed]["answers"] = WELL
    world.merge("more code (#3)", {"src/index.ts": "3\n"})
    plan = world.run("teams")
    if way == "the way back was refused":
        assert plan.code == 1 and plan.all.endswith("teams back")
    else:
        assert plan.code == 0 and "DID NOT COME TO A GOOD END" in plan.out and plan.out.rstrip().endswith("teams live") and "WHAT CHANGES" not in plan.out
    run = world.deploy()
    assert run.code == 0 and world.live == deployed and world.ends()[-1] == "DONE" and len(world.uploads()) == 1 and "DONE: commit" in run.out
    assert "This run made the look up and uploaded nothing." in run.out and run.out.rstrip().endswith("gateway-deploy.py teams")
    assert "WHAT CHANGES" in world.run("teams").out
    assert world.run("teams", "back").code == 0 and world.live == next(iter(world.versions))


def test_one_lost_answer_after_a_good_upload_is_no_end(world):
    lost = iter([(500, {})])
    world.faults = {"GET /deployments": lambda: next(lost, None) if len(world.versions) > 1 else None}
    assert world.deploy().code == 0 and world.ends() == ["BEGIN", "DONE"]


def test_somebody_else_deploys_while_it_gets_ready(world):
    def other():
        if len(world.versions) == 1:
            world.live = world.version(tag=None)
    world.faults = {"GET /": other}
    run = world.deploy()
    assert run.code == 1 and "somebody else deployed or changed the Worker while this run got ready" in run.err and UNCHANGED in run.all and world.uploads() == world.changes() == []


@pytest.mark.parametrize("act", ["live", "back"])
@pytest.mark.parametrize("brings", BAD_AFTER.values(), ids=BAD_AFTER)
def test_every_later_look_is_held_against_how_it_was_before(world, brings, act):
    """The way back was refused once. What was bad then is bad for the next run too, and the version from before is good for it."""
    before = world.live
    world.next.update(brings)
    world.faults = {BACK_CALL: (400, {"success": False, "errors": []})}
    assert world.deploy().code == 1 and world.live != before and world.ends()[-1] == "NOT_BACK"
    world.faults = {}
    run = world.run("teams", act)
    assert world.live == before and run.code == (act == "live") and world.ends()[-1] == ("WENT_BACK" if act == "live" else "DONE"), run.all


def test_a_look_that_is_made_up_twice_still_knows_how_it_was(world):
    before = world.live
    world.next.update(BAD_AFTER["a route that went"])
    world.faults = {BACK_CALL: (400, {"success": False, "errors": []})}
    for _ in range(3):
        assert world.deploy().code == 1 and world.live != before and world.ends()[-1] == "NOT_BACK"
    world.faults = {}
    assert world.deploy().code == 1 and world.live == before and world.ends()[-1] == "WENT_BACK" and len(world.uploads()) == 1


def test_back_to_a_version_that_answers_otherwise_than_it_did(world):
    before = world.live
    world.deploy()
    world.versions[before]["answers"] = ill(**{"GET /v1/admin/cities": 404})
    run = world.run("teams", "back")
    assert run.code == 1 and "the gateway answers otherwise than before: GET /v1/admin/cities" in run.err and world.ends()[-1] == "NOT_KNOWN"


def test_one_good_look_after_a_way_back_is_not_enough(world):
    before = world.live
    world.deploy()
    world.watch = 0.6
    looks = iter([None])
    world.faults = {"GET /healthz": lambda: next(looks, (500, {})) if world.live == before else None}
    run = world.run("teams", "back")
    assert run.code == 1 and "the way back did not end well" in run.err and world.live == before


@pytest.mark.parametrize("later, code", [(401, 0), (404, 1)])
def test_back_after_a_log_line_that_has_no_look(world, later, code):
    """Nobody knows how it answered before. Then the first good look is what the later ones are held against."""
    before = world.live
    world.deploy()
    world.write(world.log_file, re.sub(r" look=\S+", "", world.log_file.read_text()))
    first = iter([(401, {})])
    world.faults = {"GET /v1/status": lambda: next(first, (later, {}))}
    run = world.run("teams", "back")
    assert run.code == code and world.live == before and ("answers otherwise than before: GET /v1/status" in run.err) == bool(code), run.all


@pytest.mark.parametrize("act", ["live", "back"])
def test_a_way_back_that_cloudflare_brings_slowly(world, act):
    before = world.live
    world.next["answers"] = ILL["not ok"] if act == "live" else WELL
    world.watch = 0.8
    if act == "back":
        assert world.deploy().code == 0
    slow = iter([(500, {})] * 6)
    world.faults = {"GET /healthz": lambda: next(slow, None) if len(world.versions) > 1 and world.live == before else None}
    run = world.run("teams", act)
    assert world.live == before and world.ends()[-1] == ("WENT_BACK" if act == "live" else "DONE") and next(slow, None) is None, run.all


def test_somebody_else_deploys_at_the_same_time(world):
    world.tool_does(upload="another tag")
    run = world.deploy()
    assert run.code == 1 and "somebody else deployed" in run.err and world.changes() == [] and world.ends() == ["BEGIN", "NOT_KNOWN"]
    assert "Now neither what it was bringing nor the version from before is live." in world.run("teams").out
    back = world.run("teams", "back")   # a deploy of ours stands in the log, though nobody knows whether it came
    assert back.code == 1 and "something else is live" in back.err and world.changes() == []
    world.live = world.version(tag=world.head)   # now ours comes late, after all
    assert "Now what it was bringing is live." in world.run("teams").out
    assert world.deploy().code == 0 and world.ends()[-1] == "DONE" and len(world.uploads()) == 1


@pytest.mark.parametrize("bindings", [BINDINGS, BINDINGS[:-1]], ids=["the same bindings", "others"])
def test_the_same_commit_deployed_by_hand_is_not_ours(world, bindings):
    """After an upload with no clear end a person deploys that commit by hand, and the settings name the version, as the page says."""
    world.tool_does(upload="fails")
    assert world.deploy().code == 1
    hand = world.live = world.version(tag=None, bindings=bindings)
    world.settings["teams"].update(first_version=hand, first_commit=world.head)
    world.save_settings()
    world.tool_does()
    plan = world.run("teams")
    assert "Now neither what it was bringing nor the version from before is live." in plan.out and "NOTHING TO DO" in plan.out and "DID NOT COME" not in plan.out
    for act in ("live", "back"):
        assert world.run("teams", act).code == 1 and world.live == hand and world.changes() == [], act


def test_somebody_else_deploys_while_it_looks(world):
    def other():
        if len(world.versions) == 2 and len(world.looks) > 12:
            world.live = world.version(tag=None)
    world.faults = {"GET /": other}
    run = world.deploy()
    assert run.code == 1 and "somebody else deployed" in run.err and world.changes() == [] and world.live == list(world.versions)[2]


def test_cloudflare_is_silent_after_the_upload(world):
    world.faults = {"GET /deployments": lambda: (0, "") if len(world.versions) > 1 else None}
    run = world.deploy()
    assert run.code == 1 and "It is not known whether the new version came, or still comes" in run.err and world.ends() == ["BEGIN", "NOT_KNOWN"] and world.changes() == []


def test_cloudflare_falls_silent_while_it_looks(world):
    before, asked = world.live, []

    def silent():
        asked.append(1)
        return (0, "") if len(world.versions) > 1 and len(asked) > 4 and world.live != before else None
    world.faults = {"GET /deployments": silent}
    run = world.deploy()
    assert run.code == 1 and world.live == before and world.ends() == ["BEGIN", "BAD_LOOK", "WENT_BACK"], run.all


# --- back ----------------------------------------------------------------------------------------------------------------------------


def test_back(world):
    before = world.live
    world.deploy()
    deployed = world.live
    run = world.run("teams", "back")
    assert run.code == 0 and world.live == before and f"DONE: version {before} is live again" in run.out, run.all
    assert world.ends() == ["BEGIN", "DONE", "BEGIN", "DONE"] and f"teams back DONE commit={world.head} before={deployed} after={before}" in world.log()[3]
    assert run.opened == ["cloudflare/api-token"] and run.started == []
    again = world.run("teams", "back")
    assert again.code == 1 and "is live already" in again.err and len(world.changes()) == 1 and world.ends()[-1] == "STOPPED"
    assert world.deploy().code == 0   # and forward again


def test_back_without_github_and_with_an_ill_gateway(world):
    before = world.live
    world.deploy()
    world.repository.rename(world.home / "away")
    world.versions[world.live]["answers"] = ILL["not ok"]
    run = world.run("teams", "back")
    assert run.code == 0 and world.live == before and "The gateway answers as it did before that." in run.out


def test_back_when_the_gateway_stays_ill(world):
    world.deploy()
    world.faults = {"GET /healthz": (500, {})}
    run = world.run("teams", "back")
    assert run.code == 1 and "It is not known here whether the gateway is well" in run.err and world.ends()[-1] == "NOT_KNOWN"


def test_back_that_is_refused(world):
    world.deploy()
    deployed = world.live
    world.faults = {BACK_CALL: (400, {"success": False, "errors": []})}
    run = world.run("teams", "back")
    assert run.code == 1 and world.live == deployed and "the way back did not end well" in run.err


def test_back_without_a_deploy_of_this_program(world):
    stopped_before_anything(world, world.run("teams", "back"), "has no deploy of this program to go back from")


def test_back_after_a_first_upload_that_never_came(world):
    world.tool_does(upload="fails")
    world.deploy()
    run = world.run("teams", "back")
    assert run.code == 1 and "the log has no deploy of this program to go back from" in run.err and world.changes() == []


def test_back_when_something_else_is_live(world):
    world.deploy()
    world.live = world.version(tag=None)
    run = world.run("teams", "back")
    assert run.code == 1 and "something else is live" in run.err and world.changes() == []
    world.live = world.version(tag=world.head)   # the same commit, by another hand: a secret was changed since
    assert "something else is live" in world.run("teams", "back").err and world.changes() == []


@pytest.mark.parametrize("how", ["killed", "silent, and slow to be well"])
def test_back_twice_never_goes_one_step_too_far(world, how):
    """An upload with no clear end did come. The first `back` proves it, and the second has nothing more to go back from."""
    world.deploy()
    second = world.live
    world.merge("bad (#3)", {"src/index.ts": "3\n"})
    if how == "killed":
        world.tool_does(upload="signal 9")
        assert world.deploy().code == -9
    else:
        world.faults = {"GET /deployments": lambda: (0, "") if len(world.versions) > 2 else None}
        assert world.deploy().code == 1
        world.faults = {"GET /healthz": (500, {})}
    first = world.run("teams", "back")
    assert world.live == second and first.code == (how != "killed"), first.all
    world.faults = {}
    if how != "killed":
        assert "Now what it was bringing is live." in world.run("teams").out   # the `back` before it
    again = world.run("teams", "back")
    assert again.code == 1 and world.live == second and "is live already" in again.err, again.all


def test_back_twice_after_an_upload_that_never_came(world):
    before = world.live
    world.deploy()
    world.merge("bad (#3)", {"src/index.ts": "3\n"})
    world.tool_does(upload="fails")
    world.deploy()
    assert world.run("teams", "back").code == 0 and world.live == before
    again = world.run("teams", "back")
    assert again.code == 1 and world.live == before and "is live already" in again.err


def test_back_after_a_person_went_back_during_the_look(world):
    """The line in the log names the version that came, so `back` knows that the one from before it is live already."""
    world.deploy()
    second = world.live
    world.merge("bad (#3)", {"src/index.ts": "3\n"})

    def person():
        if len(world.versions) == 3 and world.looks.count(world.live) > 8:
            world.live = second
    world.faults = {"GET /": person}
    assert world.deploy().code == 1 and world.live == second and world.ends()[-1] == "NOT_KNOWN"
    world.faults = {}
    back = world.run("teams", "back")
    assert back.code == 1 and "is live already" in back.err and world.live == second and world.changes() == []


@pytest.mark.parametrize("act", ["plan", "live", "back"])
def test_a_word_in_the_log_that_this_program_does_not_write(world, act):
    """A line of an older form. It is never taken for a finished deploy: `back` would then say that the version from before is live already."""
    world.deploy()
    second = world.live
    lines = [f"2026-12-30T17:30:0{number}Z teams live {word} commit={'c' * 40} before={second} after={after} by=x" for number, word, after in ((0, "BEGIN", "-"), (5, "NOTHING_CHANGED", second))]
    world.write(world.log_file, world.log_file.read_text() + "\n".join(lines) + "\n")
    run = world.run("teams", act)
    assert run.code == 1 and "has a line of 2026-12-30T17:30:05Z with the word NOTHING_CHANGED, which this program does not write" in run.err and UNCHANGED[:-1] in run.err
    assert run.opened == [] and world.live == second and world.changes() == [] and len(world.log()) == 4


def test_back_passes_over_runs_that_changed_nothing(world):
    before = world.live
    world.deploy()
    world.merge("bad (#3)", {"src/index.ts": "3\n"})
    world.tool_does(upload="fails")
    assert world.deploy().code == 1
    world.merge("a migration (#4)", {"migrations/0002.sql": "x"})
    assert world.deploy().code == 1 and world.ends()[-2:] == ["NOT_KNOWN", "STOPPED"]
    assert world.run("teams", "back").code == 0 and world.live == before


def test_a_deploy_after_a_way_back_that_was_made_by_itself_has_nothing_to_go_back_from(world):
    before = world.live
    world.next["answers"] = ILL["not ok"]
    world.deploy()
    run = world.run("teams", "back")
    assert run.code == 1 and "is live already" in run.err and world.live == before


# --- a run that is cut off, and two at a time -------------------------------------------------------------------------------------------


@pytest.mark.parametrize("does, there", [("signal 9", True), ("fails", False)])
def test_a_run_that_was_killed_leaves_a_line_that_the_next_one_reads(world, does, there):
    before = world.live
    world.tool_does(upload=does)
    if not there:
        world.faults = {"GET /deployments": lambda: world.running.kill() if world.uploads() else None}
    assert world.deploy().code == -9 and world.ends() == ["BEGIN"]
    world.faults = {}
    world.tool_does()
    plan = world.run("teams")
    assert f"(`live`, commit {world.head[:12]}, by made-up/worker-1) was cut off in the middle" in plan.out
    assert ("Now what it was bringing is live" if there else "Now the version from before it is live") in plan.out
    if there:
        assert world.run("teams", "back").code == 0 and world.live == before
        assert "was cut off" not in world.run("teams").out
    else:
        run = world.deploy()
        assert run.code == 0 and "was cut off in the middle" in run.out
    (left,) = world.folder.glob("run.*")   # World.run looked for the key in it too
    gw.os.utime(left, (1, 1))
    (world.folder / "run.link").symlink_to(world.repository)
    world.killed += 1
    world.run("teams")
    assert left.exists()   # a plan changes nothing anywhere
    world.deploy()
    assert not left.exists() and world.repository.exists()


def test_what_is_cleared_away_is_not_followed(world):
    """The folder of a killed run holds a link and a file under the name of an upload's folder. Neither changes the rights of something else."""
    left, other = world.folder / "run.killed", world.home / "of-another"
    for folder in (left, other):
        folder.mkdir(parents=True)
    other.chmod(0o755)
    (left / "up.link").symlink_to(other)
    (left / "up.file").write_text("x")
    (left / "up.real").mkdir(mode=0o500)
    gw.os.utime(left, (1, 1))
    world.killed += 1
    assert world.deploy().code == 0 and not left.exists() and other.stat().st_mode & 0o777 == 0o755


@pytest.mark.parametrize("sent", [signal.SIGINT, signal.SIGTERM, signal.SIGHUP])
def test_ctrl_c_a_time_limit_or_a_closed_window_while_it_uploads(world, sent):
    world.tool_does(upload=f"signal {int(sent)}")
    run = world.deploy()
    assert run.code == 0 and "The tool did not say so: broken off" in run.out and world.ends() == ["BEGIN", "DONE"], run.all


def test_ctrl_c_while_it_looks(world):
    def breaks():
        if len(world.versions) > 1:
            world.running.send_signal(signal.SIGINT)
            time.sleep(0.2)
    world.faults = {"GET /": breaks}
    run = world.deploy()
    assert run.code == 1 and f"NOW: Commit {world.head[:12]} is live as version {world.live}, and the look after it did not come to its end." in run.err
    assert world.ends() == ["BEGIN"] and "was cut off" in world.run("teams").out if not world.faults.clear() else False


def test_ctrl_c_before_it_began(world):
    world.faults = {"GET /deployments": lambda: (world.running.send_signal(signal.SIGINT), time.sleep(0.2)) and None}
    run = world.deploy()
    assert run.code == 1 and "STOP: broken off." in run.err and UNCHANGED in run.all and world.uploads() == [] and world.log() == []


def test_a_break_or_a_fault_after_it_began_does_not_say_that_nothing_changed(world):
    world.breaks = "look_after"
    run = world.deploy()
    assert run.code == 1 and "a fault in this program itself" in run.err and "NOW: The act had begun, and it is not known here how far it came." in run.err


def test_a_reader_that_went_away_does_not_stop_the_way_back(world):
    before = world.live
    world.next["answers"] = ILL["not ok"]
    world.deaf = True
    world.deploy()
    assert world.live == before and world.ends() == ["BEGIN", "BAD_LOOK", "WENT_BACK"]


def test_two_at_a_time(world):
    world.write(world.log_file, "")
    with open(world.log_file) as other:
        fcntl.flock(other, fcntl.LOCK_EX)
        for act in ("live", "back"):
            run = world.run("teams", act)
            assert run.code == 1 and "another gateway-deploy is running" in run.err and run.opened == world.calls == []
        assert "A deploy is running at this moment" in world.run("teams").out
    assert world.deploy().code == 0


def test_two_that_start_together(world):
    done = []
    first = threading.Thread(target=lambda: done.append(world.deploy()))
    world.watch = 2
    first.start()
    end = time.monotonic() + 30
    while not world.uploads():
        assert first.is_alive() and time.monotonic() < end, done
        time.sleep(0.02)
    setup = json.loads((world.home / "setup.json").read_text())
    (world.home / "second.json").write_text(json.dumps({**setup, "seen": str(world.home / "second-seen.jsonl")}))
    other = subprocess.run([sys.executable, "-I", gw.__file__, str(world.home / "second.json"), "teams", "live"], capture_output=True, text=True, timeout=30)
    first.join()
    assert other.returncode == 1 and "another gateway-deploy is running" in other.stderr and done[0].code == 0 and len(world.uploads()) == 1


# --- the key -------------------------------------------------------------------------------------------------------------------------------


@pytest.mark.parametrize("break_it", [
    lambda w: (w.token_file.rename(w.token_file.with_name("elsewhere")), w.token_file.symlink_to(w.token_file.with_name("elsewhere"))),
    lambda w: w.token_file.chmod(0o640), lambda w: w.token_file.chmod(0o604), lambda w: w.write(w.token_file, TOKEN + "\n" + TOKEN + "\n"),
    lambda w: w.write(w.token_file, "\n"), lambda w: w.write(w.token_file, "short\n"), lambda w: w.token_file.unlink(),
    lambda w: (w.token_file.unlink(), w.token_file.mkdir(mode=0o700)), lambda w: (w.token_file.unlink(), gw.os.mkfifo(w.token_file, 0o600)),
], ids=["link", "group", "others", "two lines", "empty", "short", "missing", "folder", "pipe"])
def test_a_token_file_that_is_not_as_it_should_be(world, break_it):
    break_it(world)
    run = world.deploy(timeout=30)
    assert run.code == 1 and "api-token" in run.err and world.calls == [] and world.tool_runs() == []


def test_no_part_of_the_key_is_shown_whatever_the_tool_prints(world):
    """The stand-in tool prints it whole, in halves, sign by sign, with colours in it and in quotes. World.run looks for any six signs of it."""
    world.tool_does(upload="fails")
    run = world.deploy()
    assert "(a key)" in run.err and "the upload ended with a fault" in run.err
    assert any("(a key)" in line for line in world.log())


def the_program():
    spec = importlib.util.spec_from_file_location("gateway_deploy_itself", gw.PROGRAM)
    program = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(program)
    return program


def test_the_filter_itself():
    program = the_program()
    program.hide(TOKEN)
    assert program.scrub(f"a {TOKEN} b {TOKEN[3:12]}, {TOKEN[-6:]}\0") == "a (a key) b (a key), (a key) "
    assert program.scrub("words that hold none") == "words that hold none"
    assert program.scrub(TOKEN + TOKEN) == "(a key)"
    assert program.scrub("x: " + " ".join(TOKEN) + "\n") == "x: (a key)\n" and program.scrub("\n".join((TOKEN[:3], TOKEN[3:9], "x"))) == "(a key)\nx"
    assert TOKEN[:5] in program.scrub(TOKEN[:5])
    assert program.foreign("\x1b[31m" + TOKEN[:4] + "\x1b[0m" + TOKEN[4:] + ".") == "(a key)"
    assert program.TOKEN == Path(program.pwd.getpwuid(program.os.getuid()).pw_dir, ".config/citadel-mayor/cloudflare/api-token")


def test_nothing_of_the_callers_environment_counts(world):
    here = f"http://127.0.0.1:{world.port}"
    world.env.update(http_proxy=here, https_proxy=here, all_proxy=here, SSL_CERT_FILE="/dev/null", GIT_DIR="/nowhere", GIT_CONFIG_COUNT="1", GIT_CONFIG_KEY_0="url.x.insteadOf",
                     GIT_CONFIG_VALUE_0="file://", TMPDIR="/nowhere", PATH="/nowhere", HOME="/nowhere", GC_AGENT="a b\n2026 teams live DONE \x1b[2J" + "x" * 200)
    run = world.deploy()
    assert run.code == 0, run.all
    assert len(world.log()) == 2 and all(re.search(r" by=a-b-2026-teams-live-DONE-2J?x*\S*( look=\S+)?$", line) and len(line) < 400 for line in world.log())
    world.env = {}
    world.merge("again (#3)", {"src/index.ts": "3\n"})
    world.deploy()
    assert re.search(r" by=\S+@terminal$", world.log()[-1])


def test_the_work_is_done_by_the_python_of_the_settings_in_its_isolated_mode(world):
    run = world.run("teams", "live", isolated=False)   # it starts itself anew in that mode: World.run looks at both starts
    assert run.code == 0 and run.opened == ["cloudflare/api-token"]
    for number, mode in enumerate((False, True)):   # as if it had started itself: what a caller types under that name counts for nothing
        world.env, world.bare = {"GATEWAY_DEPLOY_CALLER": "4711 made-up/worker-2"}, True
        world.merge("again", {"src/index.ts": f"{number}\n"})
        assert world.run("teams", "live", isolated=mode).code == 0 and world.starts == 2 and re.search(r" by=[\w.-]+@terminal$", world.log()[-1])
    world.env, world.bare = {}, False
    world.settings["python"] = str(world.home / "no-python")
    world.save_settings()
    run = world.run("teams")
    assert run.code == 1 and "the Python that the settings name cannot be read" in run.err and run.opened == []
    world.write(world.home / "a-script", f'#!/bin/bash\necho x >> "{world.home}/turns"\nexec "{sys.executable}" "$@"\n', 0o755)
    world.settings["python"] = str(world.home / "a-script")   # bash adds words of its own to the environment
    world.save_settings()
    run = world.run("teams")
    assert run.code == 1 and "is a script. It must be the program itself" in run.err and run.opened == [] and not (world.home / "turns").exists()


def test_the_python_that_runs_must_be_the_one_of_the_settings(monkeypatch):
    program = the_program()
    monkeypatch.setattr(program.sys, "flags", gw.SimpleNamespace(isolated=1))
    own = {"GATEWAY_DEPLOY_CALLER": f"{gw.os.getpid()} made-up/worker-1"}
    for environment, python, good in ((own, sys.executable, True), (own, "/bin/sh", False), ({**own, "SSL_CERT_FILE": "x"}, sys.executable, False)):
        monkeypatch.setattr(program.os, "environ", dict(environment))
        if good:
            assert program.who_calls({"python": python}, []) == "made-up/worker-1" and program.os.environ == {}
        else:
            with pytest.raises(program.Stop, match="did not start anew as it should"):
                program.who_calls({"python": python}, [])


def test_a_callers_name_stays_one_word_in_the_log(monkeypatch):
    """Also with the right process number it is only what a caller says. Spaces and line ends could make a second line of the log."""
    program = the_program()
    monkeypatch.setattr(program.sys, "flags", gw.SimpleNamespace(isolated=1))
    monkeypatch.setattr(program.os, "environ", {"GATEWAY_DEPLOY_CALLER": f"{gw.os.getpid()} me look=1:401\n2026 teams live DONE " + "x" * 300})
    name = program.who_calls({"python": sys.executable}, [])
    assert re.fullmatch(r"[\w@./-]{1,120}", name) and name.startswith("me-look-1-401-2026-teams-live-DONE-x")


def test_no_path_of_the_caller_says_which_python_starts_it():
    assert gw.PROGRAM.read_text().splitlines()[0] == "#!/usr/bin/python3 -I"


def test_an_older_python_can_start_it():
    """macOS has Python 3.9 in /usr/bin. It must come as far as the new start."""
    tree = ast.parse(gw.PROGRAM.read_text(), feature_version=(3, 9))
    names = {name.name for node in tree.body if isinstance(node, ast.Import) for name in node.names}
    assert "argparse" in names and "tomllib" not in names


def test_a_log_that_cannot_be_written_holds_up_no_way_back(tmp_path, capsys):
    program = the_program()
    (tmp_path / "log").write_text("")
    log = program.Log(program.GATEWAYS["teams"], "made-up")
    log.file = gw.os.open(tmp_path / "log", gw.os.O_RDONLY)
    with pytest.raises(program.Stop, match="cannot be written"):
        log.write("live", "BEGIN", "a" * 40, "-")
    assert not log.begun
    log.write("live", "BAD_LOOK", "a" * 40, "-", words="the reason")
    assert "This line is not in the log" in (said := capsys.readouterr().err) and "BAD_LOOK" in said and "the reason" in said
    gw.os.close(log.file)


# --- settings, the log, and the rest -----------------------------------------------------------------------------------------------------------


def test_the_settings_must_be_there_and_private(world):
    world.settings_file.chmod(0o644)
    texts = [None, "{", "[]", *(json.dumps({**world.settings, name: value}) for name, value in (("account", "x"), ("node", "node"), ("tool_sum", 7), ("teams", {}))),
             *(json.dumps({**world.settings, "teams": {**world.settings["teams"], **more}}) for more in ({"first_commit": "abc"}, {"first_version": "2026-12-13"}))]
    for text in texts:
        if text is not None:
            world.write(world.settings_file, text)
        run = world.deploy()
        assert run.code == 1 and "settings.json" in run.err and run.opened == run.started == world.calls == world.log() == []


def test_a_log_that_is_a_link_is_not_written(world):
    world.log_file.symlink_to(world.home / "elsewhere")
    run = world.deploy()
    assert run.code == 1 and "cannot be written" in run.err and run.opened == [] and not (world.home / "elsewhere").exists()


def test_a_refused_run_stands_in_the_log(world):
    world.merge("a migration (#3)", {"migrations/0002.sql": "x"})
    world.deploy()
    assert len(world.log()) == 1 and " teams live STOPPED commit=- before=- after=- by=made-up/worker-1 more than the code has changed" in world.log()[0]


def test_github_does_not_answer(world):
    world.repository.rename(world.home / "away")
    stopped_before_anything(world, world.deploy(), "main could not be read from GitHub: git clone")


def test_a_tool_that_cannot_be_started(world):
    (world.tool / "node").chmod(0o644)
    stopped_before_anything(world, world.deploy(), "node cannot be started")


def test_a_fault_of_the_program_shows_its_kind_alone(world):
    world.breaks = "sum_of"
    run = world.deploy()
    assert run.code == 1 and "a fault in this program itself (RuntimeError, line " in run.err and "words with" not in run.all


def test_started_by_its_path_it_takes_no_module_from_elsewhere(tmp_path):
    (tmp_path / "json.py").write_text("raise SystemExit('a planted module')")
    done = subprocess.run([str(gw.PROGRAM), "--help"], env={"PATH": "/nowhere", "PYTHONPATH": str(tmp_path)}, cwd=tmp_path,
                          capture_output=True, text=True, timeout=30)
    assert done.returncode == 0 and "It takes the gateway's name and one of these words, and nothing else" in done.stdout, done.stderr


def test_the_page_has_every_sentence_that_a_run_ends_with():
    page = " ".join((HERE.parent / "ops/gateway-deploy.md").read_text().split())
    for words in ("DONE", "NOTHING TO DO", "Nothing was changed", "It went back", "The gateway needs a person now", "It is not known whether the new version came", "had no clear end", "was bad, and its version is still live", "is not in the log", "is a script", "did not start anew",
                  "builds into more than the one file", "somebody else deployed",
                  "A person looks first at", "it is not known which commit is live", "Its sum is", "was cut off in the middle", "another gateway-deploy is running",
                  "something else is live", "has no tag of this program", "the gateway does not", "is live already", "takes the gateway's name and nothing else", "DID NOT COME TO A GOOD END",
                  "has no good end", "Not all the time", "The act had begun", "looked_at", "while this run got ready",
                  "the last look after this very code was bad", "which this program does not write", "does not count: then it goes back from the deploy before that one", "without its source map"):
        assert words in page, words
