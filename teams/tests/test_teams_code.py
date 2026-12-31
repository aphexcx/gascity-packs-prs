"""teams/ops/teams-code.py against stand-ins for the gateway, the box runner and a box (teams_code_world.py).

World.run looks after each run for the token and for every code in all that was printed, in every command line, in
the log, in the texts that the box runner keeps and in every other file of this Mac's home.
"""
import fcntl
import importlib.util
import json
from pathlib import Path
import re
import signal
import subprocess
import sys

import pytest

HERE = Path(__file__).resolve().parent
_spec = importlib.util.spec_from_file_location("teams_code_world", HERE / "teams_code_world.py")
tw = importlib.util.module_from_spec(_spec)
sys.modules["teams_code_world"] = tw
_spec.loader.exec_module(tw)

BOX, OURS, TOKEN, GATEWAY = tw.BOX, tw.OURS, tw.TOKEN, tw.GATEWAY
CITIES, CODES = "GET /v1/admin/cities", "POST /v1/admin/enroll-codes"
NO_CODE = "No code was made, and the box got no key."
AGAIN = f"enrol {BOX} --customer --live"


@pytest.fixture(scope="session")
def stubs(tmp_path_factory):
    return tw.make_stubs(tmp_path_factory.mktemp("stubs"))


@pytest.fixture
def world(tmp_path, stubs):
    made = tw.World(tmp_path, stubs)
    yield made
    made.close()


def refused_before_the_key(world, run, *words):
    """It stopped, no key file was opened, nobody was called, and the box got nothing but at most the one look."""
    assert run.code == 1, run.all
    assert run.opened == [] and world.calls == [] and world.codes == {}
    assert len(run.started) <= 1 and world.gc_calls() in ([], ["teams status --json"])
    for word in words:
        assert word in run.all, run.all


# --- the plan -----------------------------------------------------------------------------------------------


def test_the_plan_changes_nothing_and_says_whose_box_it_is(world):
    run = world.run("enrol", BOX)
    assert run.code == 0, run.all
    assert run.opened == run.started == world.calls == world.log() == world.kept() == []
    assert "Nothing is done yet" in run.out and f"{BOX} is a customer's box" in run.all
    assert run.out.rstrip().endswith(AGAIN)
    assert f"{OURS} is one of our own boxes" in world.run("enrol", OURS).all
    assert world.run("enrol", OURS).out.rstrip().endswith(f"enrol {OURS} --ours --live")


def test_the_plan_says_what_becomes_of_a_code_when_the_run_breaks_off(world):
    assert "dies by itself after 72 hours" in world.run("enrol", BOX).all
    assert "a second run gets a new one at once" in world.run("enrol", BOX).all


@pytest.mark.parametrize("live", [[], ["--live"]])
@pytest.mark.parametrize("name, whose, words", [(BOX, "--ours", "is a customer's box"), (OURS, "--customer", "is one of our own boxes")])
def test_the_callers_word_must_fit_the_list(world, live, name, whose, words):
    refused_before_the_key(world, world.run("enrol", name, whose, *live), words, f"the call says {whose}")
    assert world.kept() == []


def test_a_live_run_wants_the_callers_word(world):
    refused_before_the_key(world, world.enrol(whose=None), "the call does not say whose box it is")
    assert world.kept() == []


# --- which box ----------------------------------------------------------------------------------------------


@pytest.mark.parametrize("name", ["corner", "Corner-Bakery", "corner-bakery ", "corner-bakery-3", "made0up001", "../x", ""])
def test_an_unknown_box_is_refused(world, name):
    refused_before_the_key(world, world.enrol(name=name), "no box has exactly this name")
    assert world.kept() == []


@pytest.mark.parametrize("name", ["Corner-Bakery", "corner bakery", "corner_bakery", "b" * 62])
def test_a_name_that_no_box_can_have_is_refused_also_when_the_list_has_it(world, name):
    world.boxes.append({"name": name, "instance": "made0up009", "customer": True})
    world.lists()
    refused_before_the_key(world, world.enrol(name=name), "no box has exactly this name")
    assert world.kept() == []


def test_two_boxes_of_one_name_are_refused(world):
    world.boxes.append({"name": BOX, "instance": "made0up009", "customer": True})
    world.lists()
    refused_before_the_key(world, world.enrol(), "more than one box")
    assert world.kept() == []


def test_one_id_under_two_names_is_refused(world):
    world.boxes.append({"name": "another-shop", "instance": tw.BOX_ID, "customer": True})
    world.lists()
    refused_before_the_key(world, world.enrol(), "more than one box")


def test_a_long_name_is_shown_whole(world):
    name = "a-bakery-with-a-very-long-name-on-the-corner-of-a-long-street"
    world.boxes[0]["name"] = name
    world.lists()
    assert f"DONE: {name} is enrolled" in world.enrol(name=name).out
    assert world.log()[0].endswith(f" {name} done")
    assert world.run("list").out.startswith(name + "  enrolled")


def test_of_two_boxes_of_a_like_name_the_named_one_is_taken(world):
    assert world.enrol().code == 0
    assert {row["argv"][0] for row in world.kept()} == {tw.BOX_ID}
    assert world.enrol(name=BOX + "-2").code == 0
    assert world.kept()[-1]["argv"][0] == "made0up003"


@pytest.mark.parametrize("change", [
    lambda w: w.boxes[0].update(customer=False),            # no customer's, and not on the list of our own
    lambda w: w.boxes[0].update(customer=None),
    lambda w: w.ours.append({"name": BOX, "id": "made0up008"}),       # our list has the name, with another id
    lambda w: w.ours.append({"name": "someone", "id": tw.BOX_ID}),    # or the id, with another name
])
def test_lists_that_do_not_agree_are_refused(world, change):
    change(world)
    world.lists()
    for whose in ("--customer", "--ours"):
        refused_before_the_key(world, world.enrol(whose=whose), "do not agree whose box")
    assert world.kept() == []


def test_a_box_of_ours_that_the_list_calls_a_customers_is_refused(world):
    world.boxes[1].update(customer=True)
    world.lists()
    for whose in ("--customer", "--ours"):
        refused_before_the_key(world, world.enrol(name=OURS, whose=whose), "do not agree whose box")


@pytest.mark.parametrize("change", [{"id": "made0up008"}, {"name": "someone"}])
def test_a_box_of_ours_must_have_its_name_and_its_id_on_our_list(world, change):
    world.ours[0].update(change)
    world.lists()
    refused_before_the_key(world, world.enrol(name=OURS, whose="--ours"), "do not agree whose box")


@pytest.mark.parametrize("name", ["boxes.json", "ours.json"])
@pytest.mark.parametrize("text", [None, "{", "[]", '{"boxes": {}}', '{"boxes": ["x"]}'])
def test_a_list_that_cannot_be_read_is_refused(world, name, text):
    (world.home / name).unlink() if text is None else (world.home / name).write_text(text)
    refused_before_the_key(world, world.enrol(), "cannot be read")


def test_an_id_that_is_none_is_refused(world):
    world.boxes[0]["instance"] = "x; reboot"
    world.lists()
    refused_before_the_key(world, world.enrol(), "has no id")
    assert world.kept() == []


# --- the look on the box, before the key is opened ---------------------------------------------------------------


def test_a_box_without_the_teams_pack_is_not_ready(world):
    world.write(world.box / "no-pack", "")
    run = world.enrol()
    refused_before_the_key(world, run, f"{BOX} is not ready for a code: its city has not imported the teams pack", NO_CODE)
    assert "older" not in run.all


@pytest.mark.parametrize("says", ['{"ok": false, "error": {"code": "json_unsupported"}}', '{"ok": false, "error": "words"}', '{"ok": false}', "{}", '{"state": ""}'])
def test_another_answer_of_gc_is_no_reason(world, says):
    world.write(world.box / "status.json", says)
    run = world.enrol()
    refused_before_the_key(world, run, "no clear answer came from the box", NO_CODE)
    assert "not ready" not in run.all


def test_a_box_without_the_teams_service_is_not_ready(world):
    (world.box / "status.json").unlink()
    refused_before_the_key(world, world.enrol(), f"{BOX} is not ready for a code", "has not imported the teams pack, or the pack's service does not run", NO_CODE)
    assert len(world.kept()) == 1


@pytest.mark.parametrize("shape", ["warns", "warns at once"])
def test_a_warning_alone_is_no_answer(world, shape):
    world.runner_does(look=shape)
    refused_before_the_key(world, world.enrol(), f"{BOX} is not ready for a code: `gc teams status` gives no answer there", NO_CODE)


def test_a_box_without_the_two_lines_is_not_ready(world):
    world.box_says(enabled=False, enrolled=False, gateway=GATEWAY)
    refused_before_the_key(world, world.enrol(), f"{BOX} is not ready for a code", "TEAMS_GATEWAY_URL and TEAMS_GATEWAY_CREDENTIAL", NO_CODE)


def test_a_box_whose_pack_has_no_inbound_is_not_ready(world):
    world.box_says()
    refused_before_the_key(world, world.enrol(), f"{BOX} is not ready for a code", "older than this command", NO_CODE)


@pytest.mark.parametrize("enrolled", [False, True])
@pytest.mark.parametrize("other", ["https://gateway.example.com", "http://teams.dynasty.computer", "https://teams.dynasty.computer.example.com", "https://teams.dynasty.computer:8443"])
def test_a_box_that_speaks_to_another_gateway_gets_no_code(world, other, enrolled):
    world.box_says(enabled=True, enrolled=enrolled, gateway=other)
    refused_before_the_key(world, world.enrol(), f"{BOX} speaks to another gateway: {other}, not to {GATEWAY}", NO_CODE)


@pytest.mark.parametrize("own", [GATEWAY.replace("teams.dynasty", "Teams.Dynasty"), GATEWAY + "/", GATEWAY.upper() + "/"])
def test_our_own_gateway_in_another_spelling_is_our_own(world, own):
    world.box_says(enabled=True, enrolled=False, gateway=own)
    assert world.enrol().code == 0


@pytest.mark.parametrize("enabled", [True, False])
def test_a_box_that_does_not_name_its_gateway_is_not_ready(world, enabled):
    world.box_says(enabled=enabled, enrolled=False)
    refused_before_the_key(world, world.enrol(), f"{BOX} is not ready for a code: its teams pack is older than this command", NO_CODE)


def test_a_box_whose_gateway_is_no_web_address_is_not_ready(world):
    world.box_says(enabled=True, enrolled=False, gateway="")
    refused_before_the_key(world, world.enrol(), f"{BOX} is not ready for a code: TEAMS_GATEWAY_URL", "is no web address", NO_CODE)


@pytest.mark.parametrize("odd", [7, ["x"], "words of a box " + TOKEN, "https://x/y", "https://" + "a" * 300])
def test_a_gateway_that_is_no_origin_is_no_clear_answer_and_is_not_shown(world, odd):
    world.box_says(enabled=True, enrolled=False, gateway=odd)
    run = world.enrol()
    refused_before_the_key(world, run, "no clear answer came from the box", NO_CODE)
    assert "words of" not in run.all and "aaaa" not in run.all


def test_a_box_that_holds_a_key_is_left_alone(world):
    world.box_says(enabled=True, enrolled=True, gateway=GATEWAY)
    refused_before_the_key(world, world.enrol(), f"{BOX} holds a key to a Teams gateway already", NO_CODE, "teams-code.py list")


def test_the_look_takes_nothing_but_three_words_from_the_box(world):
    world.enrol()
    look = world.kept()[0]["text"]
    assert "[.enabled, .enrolled, .gateway]" in look and "subject" not in look


def test_a_refusal_of_the_box_runner_is_shown_and_the_owners_yes_is_handed_on(world):
    world.runner_does(look="refuse the owner of this box is asked first")
    refused_before_the_key(world, world.enrol(), "nothing was sent to the box: the owner of this box is asked first", NO_CODE)
    world.runner_does()
    yes = BOX + " answered in the group: the Teams set-up"
    assert world.enrol("--owner-yes", yes).code == 0
    for row in world.kept():
        assert row["argv"][row["argv"].index("--owner-yes") + 1] == yes


@pytest.mark.parametrize("does", ["never", "cut", "say {}", "say [true, false]", f"say [1, false, \"{GATEWAY}\"]", f"say [true, 0, \"{GATEWAY}\"]", f"say [true, null, \"{GATEWAY}\"]", "say yes"])
def test_a_look_without_a_clear_answer_ends_it(world, does):
    world.runner_does(look=does)
    refused_before_the_key(world, world.enrol(), NO_CODE)


@pytest.mark.parametrize("line", ["exit 3", "CITY_DIR=", "GC_HOME_BOX=", "CITY_DIR=/nowhere/at/all"])
def test_a_box_without_a_city_ends_it(world, line):
    world.write(world.home / "preamble.sh", tw.PREAMBLE + line + "\n")
    refused_before_the_key(world, world.enrol(), "ended with a fault", NO_CODE)
    assert world.gc_calls() == []


def test_the_runner_is_started_as_a_program_of_its_own_and_gets_the_text_on_standard_input(world):
    run = world.enrol()
    assert len(run.started) == 3
    for words in run.started:
        assert words[1:6] == ["-I", str(world.home / "runner.py"), tw.BOX_ID, "/dev/stdin", "root"]
        assert "--why" in words
        assert not any("gc teams" in word for word in words)


# --- the token's file ---------------------------------------------------------------------------------------------


def link(world):
    real = world.token_file.with_name("elsewhere")
    world.token_file.rename(real)
    world.token_file.symlink_to(real)


@pytest.mark.parametrize("break_it", [
    link,
    lambda w: w.token_file.chmod(0o640),
    lambda w: w.token_file.chmod(0o604),
    lambda w: w.write(w.token_file, TOKEN + "\n" + TOKEN + "\n"),
    lambda w: w.write(w.token_file, TOKEN + " x\n"),
    lambda w: w.write(w.token_file, "\n"),
    lambda w: w.write(w.token_file, "short\n"),
    lambda w: w.token_file.write_bytes(b"\xff\xfe" * 20),
    lambda w: w.token_file.unlink(),
    lambda w: (w.token_file.unlink(), w.token_file.mkdir(mode=0o700)),
], ids=["link", "group", "others", "two lines", "two words", "empty", "short", "no text", "missing", "folder"])
def test_a_token_file_that_is_not_as_it_should_be(world, break_it):
    break_it(world)
    run = world.enrol()
    if (moved := world.token_file.with_name("elsewhere")).exists():
        moved.unlink()
    assert run.code == 1 and world.calls == [] and world.codes == {} and NO_CODE in run.all
    assert "ADMIN_TOKEN" in run.err


def test_a_pipe_in_place_of_the_token_does_not_hold_the_run_up(world):
    world.token_file.unlink()
    tw.os.mkfifo(world.token_file, 0o600)
    run = world.enrol(timeout=20)
    world.token_file.unlink()
    assert run.code == 1 and world.calls == [] and NO_CODE in run.all and "must be a file that only you can read" in run.all


# --- the gateway ---------------------------------------------------------------------------------------------------


@pytest.mark.parametrize("row", [tw.city(BOX), tw.city(BOX, box_name="x"), tw.city("x", box_name=BOX), tw.city(" Corner-Bakery ", box_name="x")])
def test_a_name_with_a_live_key_is_refused(world, row):
    world.cities.append(row)
    run = world.enrol()
    assert run.code == 1 and world.codes == {} and len(world.kept()) == 1
    assert f"{BOX} is enrolled already: on the gateway's list {row['id']}, named {row['name'].strip()}, since 20" in run.all
    assert "wait two minutes and run this again" in run.all and "five minutes" not in run.all and f"teams-code.py end {BOX} shows" in run.all and NO_CODE in run.all


def test_every_live_enrolment_of_a_name_is_named_by_its_id(world):
    world.cities += [tw.city(BOX), tw.city(BOX, credentials=0), tw.city("another", box_name=BOX), tw.city("quiet-shop")]
    run = world.enrol()
    assert run.code == 1 and [row["id"] in run.all for row in world.cities] == [True, False, True, False]


def test_the_plan_says_that_enrolled_is_not_yet_messages(world):
    assert "the box also needs a route for Teams" in world.run("enrol", BOX).all


def test_an_enrolment_that_was_ended_does_not_stand_in_the_way(world):
    world.cities += [tw.city(BOX, credentials=0), tw.city(BOX + "-2"), tw.city("x")]
    run = world.enrol()
    assert run.code == 0, run.all
    assert world.live().count(BOX) == 1


@pytest.mark.parametrize("status, error", [(400, "bad_request"), (401, "unauthorized"), (403, "forbidden"), (404, "not_found"), (405, "method_not_allowed"), (413, "too_large")])
def test_each_refusal_of_the_gateway(world, status, error):
    for call in (CITIES, CODES):
        world.faults = {call: (status, {"error": error})}
        run = world.enrol()
        assert run.code == 1 and world.codes == {}
        assert f"HTTP {status}, {error}" in run.all and NO_CODE in run.all and AGAIN in run.all
        assert not any("enroll --code" in call for call in world.gc_calls())


@pytest.mark.parametrize("status, body", [(500, {"error": "internal"}), (503, "<html>busy</html>"), (200, "no json"), (200, "[]"), (200, {}), (0, ""),
                                          (200, {"code": "ABCD-EFGH", "expires_at": 1}), (200, {"code": "ILOU-ILOU-ILOU-ILOU"}),
                                          (200, {"code": "$(x)-0000-0000-0000", "expires_at": 1}), (200, {"code": ["0"], "expires_at": 1})])
def test_an_answer_without_a_code_leaves_it_open_whether_one_was_made(world, status, body):
    world.faults = {CODES: (status, body)}
    run = world.enrol()
    assert run.code == 1 and "It is not known whether the gateway made a code" in run.all
    assert "nobody has it" in run.all and "The box got none" in run.all and AGAIN in run.all
    assert not any("enroll --code" in call for call in world.gc_calls())


@pytest.mark.parametrize("body", ["no json", {}, {"cities": {}}, {"cities": ["x"]}, {"cities": [{"name": BOX}]},
                                  {"cities": [{**tw.city(BOX), "credentials": "1"}]}, {"cities": [{**tw.city(BOX), "name": None}]}])
def test_a_list_that_is_none_ends_it_before_a_code_is_made(world, body):
    world.faults = {CITIES: (200, body)}
    run = world.enrol()
    assert run.code == 1 and world.codes == {} and NO_CODE in run.all


@pytest.mark.parametrize("call", [CITIES, CODES])
@pytest.mark.parametrize("status", [301, 302, 303, 307, 308])
def test_a_redirect_is_not_followed(world, call, status):
    world.faults = {call: (status, f"http://127.0.0.1:{world.port}/elsewhere")}
    run = world.enrol()
    assert run.code == 1 and f"HTTP {status}" in run.all and NO_CODE in run.all
    assert not any("elsewhere" in made for made in world.calls)


def test_words_of_the_gateway_are_shown_without_a_key_in_them(world):
    world.faults = {CITIES: (400, {"error": f"you sent {TOKEN}\x1b[2J"})}
    run = world.enrol()
    assert run.code == 1 and "\x1b" not in run.err


def test_a_code_that_the_gateway_repeats_is_not_shown(world):
    def repeats(_):
        return (400, {"error": " and ".join("-".join(re.findall("....", code)) + " " + code for code in world.codes)}) if world.codes else None
    world.faults = {CITIES: repeats}
    run = world.enrol()
    assert run.code == 1 and "HTTP 400, (a key) (a key)" in run.all


def test_the_key_goes_through_no_proxy(world):
    world.env = {name: f"http://127.0.0.1:{world.port}" for name in ("http_proxy", "https_proxy", "all_proxy")}
    world.run("list")
    assert world.calls == [CITIES]


def test_a_long_run_of_signs_from_the_gateway_is_not_shown(world):
    somebodys = "made0up0key0of0somebody0else"
    world.faults = {CITIES: (400, {"error": f"not {somebodys} again"})}
    run = world.enrol()
    assert run.code == 1 and "HTTP 400, not (...) again" in run.all and somebodys not in run.all + world.log()[0]


def test_an_answer_that_was_lost_after_the_code_was_made(world):
    world.faults = {CODES: world.mint_and_lose_the_answer}
    run = world.enrol()
    assert run.code == 1 and len(world.codes) == 1 and world.live() == []
    assert "It is not known whether the gateway made a code" in run.all and "dies by itself after 72 hours" in run.all
    world.faults = {}
    assert world.enrol().code == 0   # a second run gets a new one at once
    assert len(world.codes) == 2 and world.live() == [BOX]


# --- the code, from the gateway to the box ---------------------------------------------------------------------------


def test_done(world):
    run = world.enrol()
    assert run.code == 0, run.all
    assert f"DONE: {BOX} is enrolled. It spent its code and keeps its key, and the gateway shows it." in run.all
    assert "NEXT: write one line to the assistant in Teams. Its answer says that messages arrive." in run.all
    assert world.calls == [CITIES, CODES, "POST /v1/enroll", CITIES]
    assert run.opened == ["teams/ADMIN_TOKEN"]
    (code,) = world.codes
    assert world.gc_calls() == ["teams status --json", f"teams enroll --code {code} --name {BOX}"]
    assert world.live() == [BOX] and world.masks() == [] and (world.box / "key").exists()
    (line,) = world.log()
    assert re.fullmatch(rf"\d{{4}}-\d\d-\d\dT\d\d:\d\d:\d\dZ {BOX} done", line)
    assert world.log_file.stat().st_mode & 0o777 == 0o600


def test_every_letter_of_a_code_comes_through_the_mask(world):
    """The box takes the mask off again as the program put it on: for all 32 letters, and for the ends of what a mask can hold."""
    for mask in ("0 255 31 32 1 128 64 7 200 254 33 63 95 96 224 223", "15 14 13 12 11 10 9 8 7 6 5 4 3 2 1 0"):
        for letters in (tw.LETTERS[::2], tw.LETTERS[1::2]):
            world.cities.clear()
            world.codes[letters] = {"city": BOX, "ends": 1 << 40, "used": False}
            world.faults = {CODES: (200, {"code": "-".join(re.findall("....", letters)), "expires_at": 1 << 40})}
            world.runner_does(mask=f"only /tmp/teams-code.abcdefghij\n{mask}")
            (world.box / "tmp/teams-code.abcdefghij").mkdir()
            (world.box / "tmp/teams-code.abcdefghij/mask").write_text(f" {mask}\n")
            assert world.enrol().code == 0
            assert world.gc_calls()[-1] == f"teams enroll --code {letters} --name {BOX}"


def test_the_mask_is_new_each_time(world):
    world.write(world.box / "refuses", "")
    masked = set()
    world.faults = {CODES: (200, {"code": "0000-0000-0000-0000", "expires_at": 1 << 40})}
    for _ in range(2):
        world.enrol()
        masked.add(re.search(r" /tmp/teams-code\.\w+ (\w{16}) corner-bakery$", world.kept()[-1]["text"].rstrip())[1])
    assert len(masked) == 2


@pytest.mark.parametrize("says", ["", "x", "/tmp/teams-code.abcdefghij", "/tmp/teams-code.abcdefghij\n1 2 3", "/etc\n" + "1 " * 16, "/tmp/teams-code.abcdefghij\n" + "1 " * 17,
                                  "/tmp/teams-code.abcdefghij\n" + "256 " + "1 " * 15, "/tmp/teams-code.abcdefghij\n" + "x " * 16, "/tmp/teams-code.a/../../x\n" + "1 " * 16])
def test_without_a_mask_no_code_is_made(world, says):
    world.runner_does(mask="say " + says)
    run = world.enrol()
    assert run.code == 1 and world.codes == {} and NO_CODE in run.all


def test_a_mask_that_lay_there_from_an_earlier_run_goes(world):
    world.faults = {CODES: (401, {"error": "unauthorized"})}
    world.enrol()
    world.runner_does()
    world.enrol()
    assert len(world.masks()) == 1
    assert (world.masks()[0].stat().st_mode & 0o777, (world.masks()[0] / "mask").stat().st_mode & 0o777) == (0o700, 0o600)


def test_nothing_else_in_the_boxs_tmp_is_deleted(world):
    """Only a folder of the box's own user, with this program's word and ten signs as its name and a file `mask` in it, is this program's."""
    tmp = world.box / "tmp"
    world.write(tmp / "teams-code.notes", "a person's")
    world.write(tmp / "teams-code.backup/mask", "another program's")
    world.write(tmp / "teams-code.abcdefghi-/mask", "nor this")
    world.write(tmp / "teams-code.0123456789/other", "no mask in it")
    world.write(tmp / "teams-code.abcdefghij", "a file with such a name")
    world.write(world.home / "box/elsewhere/mask", "behind a link")
    (tmp / "teams-code.linklinkli").symlink_to(world.home / "box/elsewhere")
    world.write(tmp / "teams-code.fromBefore/mask", "1 2 3")
    world.write(tmp / "teams-code.fromBefor2/mask", "1 2 3")
    world.write(tmp / "teams-code.fromBefor2/more", "somebody put it there")
    before = {str(path.relative_to(tmp)) for path in tmp.rglob("*")}
    assert world.enrol().code == 0
    after = {str(path.relative_to(tmp)) for path in tmp.rglob("*")}
    assert before - after == {"teams-code.fromBefore", "teams-code.fromBefore/mask", "teams-code.fromBefor2/mask"} and after <= before
    assert (world.home / "box/elsewhere/mask").exists()


def test_the_box_refuses_the_code(world):
    world.write(world.box / "refuses", "")
    run = world.enrol()
    assert run.code == 1 and "ended with a fault" in run.all
    assert f"{BOX} is NOT enrolled" in run.all and "dies by itself" in run.all and AGAIN in run.all
    assert world.live() == [] and world.masks() == []
    (code,) = world.codes
    assert code not in world.answers()   # the box's own command repeats the code when it fails
    (line,) = world.log()
    assert f" {BOX} STOP: " in line and "NOT enrolled" in line
    (world.box / "refuses").unlink()
    world.runner_does()
    assert world.enrol().code == 0
    assert len(world.log()) == 2


def test_the_runner_refuses_the_last_step(world):
    world.runner_does(spend="refuse something changed meanwhile")
    run = world.enrol()
    assert run.code == 1 and "nothing was sent to the box: something changed meanwhile" in run.all and f"{BOX} is NOT enrolled" in run.all


def test_the_box_spent_the_code_and_could_not_save_its_key(world):
    world.write(world.box / "cannot-save", "")
    run = world.enrol()
    assert run.code == 1 and "DONE" not in run.all
    assert f"The gateway shows {BOX} as enrolled, but the box did not say that it keeps its key" in run.all and AGAIN in run.all
    world.runner_does()
    run = world.enrol()   # the one next command: it says what stands and changes nothing
    assert run.code == 1 and f"{BOX} is enrolled already" in run.all and len(world.codes) == 1


@pytest.mark.parametrize("does", ["lost", "cut", "say something else"])
def test_the_box_did_it_and_its_answer_was_lost(world, does):
    world.runner_does(spend=does)
    run = world.enrol()
    assert run.code == 1 and f"The gateway shows {BOX} as enrolled, but the box did not say that it keeps its key" in run.all
    world.runner_does()
    world.box_says(enabled=True, enrolled=True, gateway=GATEWAY)
    run = world.enrol()
    assert run.code == 1 and "holds a key to a Teams gateway already" in run.all and len(world.codes) == 1


def test_a_box_that_comes_to_it_a_little_later_is_waited_for(world):
    world.runner_does(spend="late")
    world.pause = 5
    run = world.enrol()
    assert run.code == 1 and f"The gateway shows {BOX} as enrolled" in run.all


def test_the_box_never_got_it(world):
    world.runner_does(spend="never")
    run = world.enrol()
    assert run.code == 1 and f"{BOX} is NOT enrolled up to now" in run.all


def test_the_box_says_yes_and_the_gateway_shows_nothing(world):
    world.faults = {"POST /v1/enroll": (200, {"credential": "x"})}
    run = world.enrol()
    assert run.code == 1 and "DONE" not in run.all and f"{BOX} is NOT enrolled" in run.all
    assert world.calls.count(CITIES) == 2   # nothing to wait for: the box is done


def test_the_second_look_at_the_gateway_fails(world):
    world.faults = {CITIES: lambda _: (503, "") if world.codes else None}
    run = world.enrol()
    assert run.code == 1 and "DONE" not in run.all
    assert f"It is not known here whether {BOX} is enrolled" in run.all and run.err.rstrip().endswith("teams-code.py list")


# --- broken off ----------------------------------------------------------------------------------------------------------


def test_ctrl_c_before_a_code_is_made(world):
    world.faults = {CITIES: world.ctrl_c}
    run = world.enrol()
    assert run.code == 1 and "broken off" in run.all and NO_CODE in run.all
    assert "broken off" in world.log()[0]


def test_ctrl_c_while_it_lists_says_nothing_about_a_code(world):
    world.faults = {CITIES: world.ctrl_c}
    run = world.run("list")
    assert run.code == 1 and run.err == "STOP: broken off.\n" and run.out == ""


def test_ctrl_c_while_the_code_is_made(world):
    world.faults = {CODES: world.ctrl_c}
    run = world.enrol()
    assert run.code == 1 and "broken off" in run.all and "It is not known whether the gateway made a code" in run.all


@pytest.mark.parametrize("sent", [signal.SIGINT, signal.SIGTERM, signal.SIGHUP])
def test_ctrl_c_a_time_limit_or_a_closed_window_while_the_box_spends_it(world, sent):
    world.runner_does(spend=f"signal {int(sent)}")
    run = world.enrol()
    assert run.code == 1 and "broken off" in run.all and f"The gateway shows {BOX} as enrolled" in run.all
    assert len(world.log()) == 1


def test_a_fault_of_the_program_shows_its_kind_alone(world):
    world.breaks = "a_mask"
    run = world.enrol()
    assert run.code == 1 and "a fault in this program itself (RuntimeError, line " in run.all and "words with" not in run.all
    assert world.log()[0].endswith("STOP: a fault in the program")


def test_a_log_that_cannot_be_written_at_the_end_does_not_hide_the_outcome(world):
    world.breaks = "add_line"
    run = world.enrol()
    assert run.code == 0 and "DONE" in run.out and "not in the log" in run.err and "words with" not in run.all


def test_a_time_that_is_none_is_not_shown(world):
    world.cities.append(tw.city(BOX, created_at="soon"))
    assert "at a time that the gateway does not name" in world.enrol().all


# --- the log, and one run at a time -----------------------------------------------------------------------------------------


def test_without_a_log_nothing_begins(world):
    world.log_file.mkdir()
    refused_before_the_key(world, world.enrol(), "the log", NO_CODE)
    assert world.kept() == []


def test_a_log_that_is_a_link_is_not_written(world):
    world.log_file.symlink_to(world.home / "elsewhere")
    refused_before_the_key(world, world.enrol(), "the log", NO_CODE)
    assert not (world.home / "elsewhere").exists()


def test_a_second_run_at_the_same_time_is_refused(world):
    world.write(world.log_file, "an earlier line\n")
    with open(world.log_file) as other:
        fcntl.flock(other, fcntl.LOCK_EX)
        refused_before_the_key(world, world.enrol(), "another teams-code is running", NO_CODE)
    assert world.kept() == []
    assert world.enrol().code == 0
    assert world.log()[0] == "an earlier line" and len(world.log()) == 2


def test_a_live_run_that_was_refused_stands_in_the_log_too(world):
    world.enrol(name="nobody\nknows")
    world.enrol(whose="--ours")
    assert len(world.log()) == 2 and all(" STOP: " in line for line in world.log())


# --- settings, and list ---------------------------------------------------------------------------------------------------------


def test_the_settings_must_be_there_and_private(world):
    path = world.folder / "settings.json"
    path.chmod(0o644)
    refused_before_the_key(world, world.enrol(), "settings.json")
    for text in ("{", "[]", json.dumps({**world.settings, "box_runner": "runner.py"}), json.dumps({**world.settings, "boxes": 7}),
                 json.dumps({k: v for k, v in world.settings.items() if k != "our_boxes"})):
        world.write(path, text)
        refused_before_the_key(world, world.enrol(), "settings.json")
    path.unlink()
    refused_before_the_key(world, world.enrol(), "settings.json")
    assert world.kept() == []


def test_a_runner_or_a_preamble_that_is_not_there(world):
    for name in ("preamble.sh", "runner.py"):
        (world.home / name).rename(world.home / "away")
        refused_before_the_key(world, world.enrol(), NO_CODE)
        (world.home / "away").rename(world.home / name)


def test_list(world):
    world.cities += [tw.city(BOX, last_received_at=1798550000, held=7, dropped=3), tw.city(OURS, credentials=0), tw.city("quiet-shop"), tw.city("asked-as", box_name="calls-itself")]
    run = world.run("list")
    assert run.code == 0 and world.calls == [CITIES] and run.opened == ["teams/ADMIN_TOKEN"] and run.started == [] and world.log() == []
    lines = run.out.splitlines()
    assert re.fullmatch(rf"{BOX} +enrolled +last notification 20\d\d-\d\d-\d\d \d\d:\d\d \S+", lines[0])
    assert re.fullmatch(rf"{OURS} +not enrolled \(its key was ended\) +no notification yet", lines[1])
    assert re.fullmatch(r"quiet-shop +enrolled +no notification yet", lines[2])
    assert lines[3].startswith("asked-as (the box says: calls-itself) ")
    assert "city_" not in run.out and len(lines) == 4


def test_list_says_which_box_gets_notifications_without_a_token(world):
    good, told = {"tokenless": 0, "last_tokenless_at": None}, r"20\d\d-\d\d-\d\d \d\d:\d\d \S+"
    world.cities += [tw.city(BOX, last_received_at=1798550000, tokenless=3, last_tokenless_at=1798550000), tw.city("quiet-shop", **good),
                     tw.city("one-shop", tokenless=1, last_tokenless_at=1798550000), tw.city(OURS, credentials=0, tokenless=2, last_tokenless_at=1798550000)]
    run = world.run("list")
    lines = run.out.splitlines()
    assert run.code == 0 and len(lines) == 7
    said = r"    {} came without Microsoft's proof token, the newest {}\. The box drops such notifications: teams-code\.md, \"Notifications without a proof token\""
    assert lines[0].startswith(BOX + "  ") and re.fullmatch(said.format("3 notifications", told), lines[1])
    assert lines[2].startswith("quiet-shop  ")
    assert lines[3].startswith("one-shop  ") and re.fullmatch(said.format("1 notification", told), lines[4])
    assert lines[5].startswith(OURS + "  ") and re.fullmatch(said.format("2 notifications", told), lines[6])


def test_list_of_a_gateway_that_does_not_count_them(world):
    world.cities += [tw.city(BOX), tw.city("quiet-shop")]
    for row in world.cities:
        del row["tokenless"], row["last_tokenless_at"]
    lines = world.run("list").out.splitlines()
    assert len(lines) == 3 and lines[2] == "This gateway does not count yet what comes without Microsoft's proof token. `gc teams status` on the box says it."


@pytest.mark.parametrize("odd", ["3", None, -1, True, 1.5, [1], "\x1b[31m9"])
def test_list_takes_only_a_number_for_a_count(world, odd):
    world.cities += [tw.city(BOX, tokenless=odd, last_tokenless_at="\x1b[31mnever")]
    run = world.run("list")
    assert run.code == 0 and "proof token, the newest" not in run.out and "\x1b" not in run.out and "does not count yet" in run.out


def test_list_takes_only_a_time_for_the_newest(world):
    world.cities += [tw.city(BOX, tokenless=2, last_tokenless_at="\x1b[31mnever")]
    run = world.run("list")
    assert run.code == 0 and "2 notifications came" in run.out and "\x1b" not in run.out and "never" not in run.out


def test_list_of_nothing_and_list_refused(world):
    assert "No box is enrolled" in world.run("list").out
    world.faults = {CITIES: (401, {"error": "unauthorized"})}
    run = world.run("list")
    assert run.code == 1 and "HTTP 401, unauthorized" in run.all and "ADMIN_TOKEN" in run.all


def test_started_by_its_path_it_takes_no_module_from_elsewhere(world, tmp_path):
    world.write(tmp_path / "planted/json.py", "raise SystemExit('a planted module')")
    env = {"PATH": f"{Path(sys.executable).parent}:/usr/bin:/bin", "HOME": str(world.home), "PYTHONPATH": str(tmp_path / "planted")}
    done = subprocess.run([str(tw.PROGRAM), "--help"], env=env, cwd=tmp_path / "planted", capture_output=True, text=True, timeout=30)
    assert done.returncode == 0 and "enrol" in done.stdout, done.stderr


def test_help_opens_nothing(world):
    run = world.run("--help")
    assert run.code == 0 and run.opened == run.started == world.calls == []


# --- the end of a key ---------------------------------------------------------------------------------------------------

END = "POST /v1/admin/end-credentials"
NONE_ENDED = "This run ended no key."
ENDED = "not enrolled (its key was ended)"


def ended_nothing(world, run, *words):
    assert run.code == 1, run.all
    assert END not in world.calls, world.calls
    assert ENDED not in run.out and NONE_ENDED in run.all, run.all
    for word in words:
        assert word in run.all, run.all


def test_the_plan_of_an_end_shows_the_row_and_changes_nothing(world):
    world.cities += [tw.city(BOX, last_received_at=1798550000), tw.city("quiet-shop"), tw.city(BOX, credentials=0)]
    row = world.cities[0]
    run = world.run("end", BOX)
    assert run.code == 0, run.all
    assert world.calls == [CITIES] and run.opened == ["teams/ADMIN_TOKEN"] and run.started == world.log() == world.kept() == []
    assert "Nothing is done yet" in run.out and f"{BOX} is a customer's box" in run.all
    assert re.search(rf"{row['id']}, named {BOX}, since 20\d\d-\d\d-\d\d \d\d:\d\d \S+, last notification 20\d\d", run.all)
    assert [other["id"] in run.all for other in world.cities] == [True, False, False]
    assert "cannot be undone" in run.all and "takes in no message from Teams" in run.all and "`gc teams status`" in run.all
    assert run.out.rstrip().endswith(f"end {BOX} --customer --live --id {row['id']}") and "--owner-yes" in run.out
    assert ENDED not in run.all


def test_the_command_of_the_plan_ends_that_one_row_once_it_has_the_reason(world):
    world.cities += [tw.city(OURS), tw.city(BOX)]
    words = "the owner's word; it's over"
    for name, more in ((OURS, []), (BOX, ["--owner-yes", words])):
        plan = world.run("end", name, *more)
        assert "the owner's word" not in plan.all and ("Add --owner-yes and the reason" in plan.all) == bool(more)
        command = tw.shlex.split(plan.out.rstrip().splitlines()[-1].partition(": ")[2])
        assert command[0].endswith("teams-code.py") and "--owner-yes" not in command
        run = world.run(*command[1:], *more)
        assert run.code == 0 and ENDED in run.out and "the owner's word" not in run.all, run.all
    assert world.live() == [] and world.log()[-1].endswith(words)


def test_an_end(world):
    world.cities += [tw.city("quiet-shop"), tw.city(BOX), tw.city(BOX, credentials=0), tw.city(BOX + "-2")]
    row = world.cities[1]
    run = world.end_key()
    assert run.code == 0, run.all
    assert world.calls == [CITIES, END, CITIES] and run.opened == ["teams/ADMIN_TOKEN"] and run.started == world.kept() == []
    assert run.out.startswith(f"DONE: {BOX}, {row['id']}: {ENDED}, by the gateway's list.")
    assert world.live() == ["quiet-shop", BOX + "-2"]
    assert "may still be open" not in run.all and "another live enrolment" not in run.all
    assert len(world.log()) == 1 and world.log()[0].endswith(f" {BOX} end done | {row['id']} | she said yes on the phone")


def test_a_second_end_ends_none_and_goes_to_the_gateway_again(world):
    """The first one may have left a connection open. Only the gateway can close it, so it is asked once more."""
    world.cities.append(tw.city(BOX))
    row = world.cities[0]
    world.sockets_close = False
    first = world.end_key()
    assert first.code == 0 and "or when the same command runs again" in first.all and "NEXT: the same command once more." in first.all
    world.sockets_close = True
    world.calls.clear()
    run = world.end_key()
    assert run.code == 0 and world.calls == [CITIES, END, CITIES] and "may still be open" not in run.all and "NEXT: nothing." in run.all
    assert run.out.startswith(f"DONE: {BOX}, {row['id']}: {ENDED}, by the gateway's list.") and "It was so before this run, which ended no key" in run.all
    plan = world.run("end", BOX, "--id", row["id"])
    assert plan.code == 1 and f"{row['id']}: {ENDED}" in plan.all and NONE_ENDED in plan.all and world.calls.count(END) == 1


@pytest.mark.parametrize("answer", [(500, {"error": "internal"}), (0, "")])
def test_a_second_end_that_does_not_come_through_claims_nothing(world, answer):
    world.cities.append(tw.city(BOX, credentials=0))
    world.faults = {END: answer}
    run = world.end_key()
    assert run.code == 0 and "It was so before this run" in run.all and "This run's call did not come through: " in run.all and "The gateway did it" not in run.all
    assert "NEXT: the same command once more." in run.all
    looks = iter([None, answer])
    world.faults = {CITIES: lambda _: next(looks)}
    run = world.end_key()
    assert run.code == 1 and f"The key of {BOX} was ended before this run. It is not known whether its connections are closed" in run.all
    assert "It is not known whether the key of" not in run.all


def test_no_live_key_of_that_name(world):
    world.cities += [tw.city(BOX + "-2"), tw.city("x" + BOX), tw.city(BOX, credentials=0), tw.city("x", box_name=BOX, credentials=0)]
    run = world.run("end", BOX)
    assert run.code == 1 and world.calls == [CITIES] and f"the gateway has no live key for {BOX}" in run.all
    assert run.all.endswith("teams-code.py list")


# which enrolment it is: our own name on it says it, never the name that a box gave itself


@pytest.mark.parametrize("more", [[], ["--customer"]])
def test_a_live_end_always_wants_the_id(world, more):
    world.cities.append(tw.city(BOX))
    run = world.run("end", BOX, "--customer", "--live", "--owner-yes", "a reason") if more else world.end_key(number=None)
    refused_before_the_key(world, run, "a live end names its enrolment", NONE_ENDED)
    assert run.all.endswith(f"teams-code.py end {BOX}") and "a reason" not in run.all


def test_a_customers_key_is_never_ended_as_one_of_our_own(world):
    """The sequence of the outside read: a customer's box that calls itself like one of ours."""
    world.cities.append(tw.city(BOX, box_name=OURS))
    row = world.cities[0]
    for more in ([], ["--id", row["id"]]):
        run = world.run("end", OURS, "--ours", "--live", *more)
        assert run.code == 1 and END not in world.calls and row["credentials"] == 1, run.all
    plan = world.run("end", OURS)
    assert plan.code == 1 and "Do it:" not in plan.all and f"{row['id']}, named {BOX} (the box says: {OURS})" in plan.all
    named = world.run("end", OURS, "--id", row["id"])
    assert named.code == 1 and f"our own name for it is {BOX}, and only the box itself said {OURS}" in named.all and named.all.endswith(f"teams-code.py end {BOX} --id {row['id']}")


def test_ours_does_not_reach_an_enrolment_that_a_customers_name_fits_as_well(world):
    world.cities.append(tw.city(OURS, box_name=BOX))
    row = world.cities[0]
    for run in (world.run("end", OURS, "--id", row["id"]), world.end_key(name=OURS, whose="--ours", yes=None), world.end_key(name=OURS, whose="--ours")):
        ended_nothing(world, run, f"the box calls itself {BOX}, and that is a customer's", "Ask the boxes desk")
    world.cities[0] = tw.city("left-long-ago", box_name=BOX)
    ended_nothing(world, world.end_key(name="left-long-ago", whose="--ours"), "that is a customer's")
    assert world.live() == ["left-long-ago"]


@pytest.mark.parametrize("rows", [[tw.city(BOX, box_name="x")], [tw.city("x", box_name=BOX)], [tw.city(BOX), tw.city(BOX)], [tw.city(BOX), tw.city("x", box_name=BOX)]],
                         ids=["two names", "only the box says so", "two of them", "one and a stranger"])
def test_when_it_is_not_plain_which_one_is_meant_the_plan_shows_them_and_wants_the_id(world, rows):
    world.cities += [{**row, "id": tw.city("")["id"]} for row in rows] + [tw.city(BOX, credentials=0)]
    run = world.run("end", BOX)
    ended_nothing(world, run, "it is not plain which enrolment is meant", *(row["id"] for row in world.cities[:-1]), "--id")
    assert world.cities[-1]["id"] not in run.all and "Do it:" not in run.all and run.all.endswith(f"end {BOX} --id ID")


def test_the_exact_id_ends_one_of_them(world):
    world.cities += [tw.city(BOX, box_name="calls-itself"), tw.city(BOX), tw.city("asked-as", box_name=BOX)]
    first, second, stranger = world.cities
    plan = world.run("end", BOX, "--id", first["id"])
    assert plan.code == 0 and f"{first['id']}, named {BOX} (the box says: calls-itself)" in plan.all and plan.out.rstrip().endswith(f"--live --id {first['id']}")
    run = world.end_key(number=first["id"])
    assert run.code == 0 and [row["credentials"] for row in world.cities] == [0, 1, 1]
    assert f"Live enrolments that have to do with this name: {second['id']}, named {BOX}" in run.all and stranger["id"] in run.all
    ended_nothing(world, world.end_key(number=stranger["id"]), "our own name for it is asked-as") if not world.calls.clear() else None
    assert world.end_key(name="asked-as", number=stranger["id"]).code == 0   # under our own name for it, with a reason


def test_a_name_that_is_no_boxs_name_is_no_command(world):
    world.cities.append(tw.city("Asked As; reboot", box_name=BOX))
    run = world.run("end", BOX, "--id", world.cities[0]["id"])
    assert run.code == 1 and "NEXT" not in run.all and "our own name for it is Asked As; reboot" in run.all


def test_the_last_words_come_from_the_look_afterwards(world):
    world.cities.append(tw.city(BOX))

    def another(body):
        world.cities.append(tw.city(BOX))
    world.faults = {END: another}
    assert f"Live enrolments that have to do with this name: {world.cities[0]['id']}" not in (run := world.end_key()).all
    assert run.code == 0 and f"Live enrolments that have to do with this name: {world.cities[1]['id']}" in run.all


def test_an_id_that_no_enrolment_of_this_name_has(world):
    world.cities += [tw.city(BOX), tw.city("quiet-shop")]
    for wanted in (world.cities[1]["id"], "city_" + "0" * 24, BOX, "", "city_"):
        ended_nothing(world, world.end_key(number=wanted), f"no enrolment of {BOX} has the id")
    assert world.live() == [BOX, "quiet-shop"]


@pytest.mark.parametrize("live", [[], ["--live"]])
def test_an_id_that_is_given_twice_is_refused(world, live):
    world.cities += [tw.city(BOX), tw.city(BOX)]
    one, two = (row["id"] for row in world.cities)
    for ids in (["--id", one, "--id", two], ["--id", one, f"--id={one}"]):
        run = world.run("end", BOX, "--customer", *live, *ids, "--owner-yes", "a reason")
        assert run.code == 2 and "--id is given twice" in run.err and run.opened == world.calls == world.log() == []


# whose box it is, and the word for it


@pytest.mark.parametrize("live", [[], ["--live"]])
@pytest.mark.parametrize("name, whose, words", [(BOX, "--ours", "is a customer's box"), (OURS, "--customer", "is one of our own boxes")])
def test_an_end_needs_the_word_that_fits_the_lists(world, live, name, whose, words):
    refused_before_the_key(world, world.run("end", name, whose, *live), words, f"the call says {whose}", NONE_ENDED)


def test_an_end_wants_the_callers_word(world):
    refused_before_the_key(world, world.end_key(whose=None), "the call does not say whose box it is", f"end {BOX}")
    refused_before_the_key(world, world.end_key(name="Corner-Bakery"), "no box has exactly this name")


@pytest.mark.parametrize("yes", [None, "", " \t", "\u200b", "\x1b\x07", "\u2060 \u00ad", "--", "..."])
def test_a_customers_key_ends_only_with_a_reason(world, yes):
    world.cities += [tw.city(BOX), tw.city(OURS)]
    refused_before_the_key(world, world.run("end", BOX, "--customer", "--live", "--id", world.cities[0]["id"], *([] if yes is None else [f"--owner-yes={yes}"])), "--owner-yes", NONE_ENDED)
    yes = None   # one of our own needs none
    assert world.end_key(name=OURS, whose="--ours", yes=yes).code == 0
    assert world.live() == [BOX] and world.log()[-1].endswith(f" {OURS} end done | {world.cities[1]['id']}")


def test_the_reason_stands_in_the_log_on_one_line_and_without_a_key(world):
    world.cities.append(tw.city(BOX))
    assert world.end_key(yes=f"yes,\nshe said\x1b[2J {TOKEN}" + " and more" * 60).code == 0
    assert len(world.log()) == 1 and " | yes, she said [2J (a key) and more" in world.log()[0] and len(world.log()[0]) < 400


def test_the_reason_is_shown_nowhere_not_even_when_the_log_cannot_be_written(world):
    world.cities.append(tw.city(BOX))
    world.breaks = "add_line"
    run = world.end_key(yes="a word of the owner")
    assert run.code == 0 and "not in the log" in run.err and f"{BOX} end done" in run.err and "a word of the owner" not in run.all
    world.breaks, world.faults = "", {END: (500, {"error": "internal"})}
    world.cities[0]["credentials"] = 1
    assert "a word of the owner" not in world.end_key(yes="a word of the owner").all and world.log()[-1].endswith(" | a word of the owner")


@pytest.mark.parametrize("whose", ["--customer", "--ours"])
def test_the_key_of_a_box_that_is_gone_from_the_lists_can_be_ended(world, whose):
    world.cities.append(tw.city("left-long-ago"))
    plan = world.run("end", "left-long-ago")
    assert plan.code == 0 and "left-long-ago is not on the city's lists any more" in plan.all and "--customer or --ours" in plan.all
    assert plan.out.rstrip().endswith(f"end left-long-ago --live --id {world.cities[0]['id']}")
    world.calls.clear()
    refused_before_the_key(world, world.end_key(name="left-long-ago", whose=whose, yes=None), "--owner-yes")
    assert world.end_key(name="left-long-ago", whose=whose).code == 0 and world.live() == []


def test_rows_without_an_id_are_not_taken_for_a_box_that_is_gone(world):
    world.boxes += [{"name": "one", "customer": True}, {"name": "two", "customer": True}]
    world.ours.append({"name": "three"})
    world.lists()
    world.cities.append(tw.city("left-long-ago"))
    assert world.end_key(name="left-long-ago").code == 0 and world.live() == []


def test_a_gone_box_that_our_own_list_still_has_is_ours(world):
    world.ours.append({"name": "old-try", "id": "made0up007"})
    world.lists()
    world.cities.append(tw.city("old-try"))
    refused_before_the_key(world, world.end_key(name="old-try"), "old-try is one of our own boxes, and the call says --customer")
    plan = world.run("end", "old-try")
    assert "The list of our own still has it" in plan.all and "--customer or --ours" not in plan.all and "end old-try --ours --live" in plan.out
    refused_before_the_key(world, world.end_key(name="old-try", whose="--ours", yes=None), "--owner-yes") if not world.calls.clear() else None
    assert world.end_key(name="old-try", whose="--ours").code == 0


def test_an_enrolment_still_wants_a_box_on_the_list(world):
    for live in ([], ["--live"]):
        refused_before_the_key(world, world.run("enrol", "left-long-ago", "--customer", *live), "no box has exactly this name")


# the gateway's answers


@pytest.mark.parametrize("status, error", [(400, "bad_request"), (401, "unauthorized"), (404, "not_found"), (404, "unknown_city"), (405, "method_not_allowed")])
def test_a_refusal_of_the_gateway_ends_no_key(world, status, error):
    world.cities.append(tw.city(BOX))
    world.faults = {END: (status, {"error": error})}
    run = world.end_key()
    assert run.code == 1 and f"HTTP {status}, {error}" in run.all and NONE_ENDED in run.all and world.live() == [BOX]
    assert ("does not have this command yet" in run.all) == (error in ("not_found", "method_not_allowed"))
    assert run.all.endswith(f"end {BOX} --id {world.cities[0]['id']}")


@pytest.mark.parametrize("answer", [(500, {"error": "internal"}), (503, "<html>busy</html>"), (0, ""), (200, "no json"), (200, {}), (200, {"ended": "1", "sockets_closed": True}),
                                    (200, {"ended": 1}), (200, {"ended": True, "sockets_closed": True})])
def test_without_a_clear_answer_it_is_not_known(world, answer):
    world.cities.append(tw.city(BOX))
    row = world.cities[0]
    world.faults = {END: answer}
    run = world.end_key()
    assert run.code == 1 and ENDED not in run.all and world.calls == [CITIES, END, CITIES]
    assert f"It is not known whether the key of {BOX} was ended" in run.all and "still shows it as live" in run.all
    assert run.all.endswith(f"end {BOX} --id {row['id']}")
    assert "It is not known whether" in world.log()[0] and world.log()[0].endswith(f" | {row['id']} | she said yes on the phone")
    row["credentials"] = 0   # the gateway came to it a little later: the next command says so
    assert f"{row['id']}: {ENDED}" in world.run("end", BOX, "--id", row["id"]).all


def test_an_answer_that_was_lost_after_the_end_is_made_good_by_the_list(world):
    world.cities.append(tw.city(BOX))
    world.faults = {END: world.end_and_lose_the_answer}
    run = world.end_key()
    assert run.code == 0 and f"{world.cities[0]['id']}: {ENDED}, by the gateway's list" in run.out
    assert "its answer was lost" in run.all and "may still be open" in run.all
    assert " end done | " in world.log()[0]


@pytest.mark.parametrize("lost", [False, True])
@pytest.mark.parametrize("second", [(500, {"error": "internal"}), (0, ""), (200, "[]"), (200, {"cities": []})])
def test_the_list_after_the_end_does_not_say_it(world, lost, second):
    world.cities.append(tw.city(BOX))
    row = world.cities[0]
    looks = iter([None, second])
    world.faults = {CITIES: lambda _: next(looks), **({END: world.end_and_lose_the_answer} if lost else {})}
    run = world.end_key()
    assert run.code == 1 and ENDED not in run.all and f"It is not known whether the key of {BOX} was ended" in run.all
    assert run.all.endswith(f"end {BOX} --id {row['id']}")


def test_the_gateway_says_yes_and_its_list_says_no(world):
    world.cities.append(tw.city(BOX))
    world.faults = {END: (200, {"ended": 1, "sockets_closed": True})}
    run = world.end_key()
    assert run.code == 1 and ENDED not in run.all and "still shows it as live" in run.all and "It is not known whether" in run.all


def test_somebody_else_ended_it_in_between(world):
    world.cities.append(tw.city(BOX))
    world.faults = {END: lambda body: world.end(body) and None}
    run = world.end_key()
    assert run.code == 0 and ENDED in run.out


def test_open_connections_that_could_not_be_closed_are_named(world):
    world.cities.append(tw.city(BOX))
    world.sockets_close = False
    run = world.end_key()
    assert run.code == 0 and ENDED in run.out and "may still be open" in run.all


def test_a_row_without_a_proper_id_is_no_list(world):
    world.cities.append(tw.city(BOX, id="x; reboot"))
    for run in (world.run("end", BOX), world.end_key()):
        assert run.code == 1 and END not in world.calls and "gave no list as it should be" in run.all and "reboot" not in run.all


@pytest.mark.parametrize("sent", [signal.SIGINT, signal.SIGTERM, signal.SIGHUP])
@pytest.mark.parametrize("done", [False, True])
def test_an_end_that_is_broken_off_asks_the_list(world, sent, done):
    world.cities.append(tw.city(BOX))

    def breaks(body):
        if done:
            world.end(body)
        world.running.send_signal(sent)
        tw.time.sleep(0.2)
        return 0, ""
    world.faults = {END: breaks}
    run = world.end_key()
    assert (run.code == 0 and ENDED in run.out) if done else (run.code == 1 and "broken off" in run.all and "It is not known whether" in run.all)
    assert len(world.log()) == 1


def test_an_end_that_is_broken_off_while_it_asks_the_list(world):
    world.cities.append(tw.city(BOX))
    looks = iter([lambda: None, world.ctrl_c])
    world.faults = {CITIES: lambda _: next(looks)()}
    run = world.end_key()
    assert run.code == 1 and "broken off" in run.all and NONE_ENDED not in run.all and f"It is not known whether the key of {BOX} was ended" in run.all
    assert ENDED not in run.all and f"end {BOX} --id {world.cities[0]['id']}" in run.all
    assert "It is not known" in world.log()[0] and world.log()[0].endswith(f" | {world.cities[0]['id']} | she said yes on the phone")


def test_an_end_that_is_broken_off_before_it_began(world):
    world.cities.append(tw.city(BOX))
    world.faults = {CITIES: world.ctrl_c}
    for run in (world.run("end", BOX), world.end_key()):
        ended_nothing(world, run, "broken off")
    assert len(world.log()) == 1 and "broken off. " + NONE_ENDED in world.log()[0]


def test_an_end_waits_for_no_other_run_and_begins_without_no_log(world):
    world.write(world.log_file, "an earlier line\n")
    with open(world.log_file) as other:
        fcntl.flock(other, fcntl.LOCK_EX)
        refused_before_the_key(world, world.end_key(), "another teams-code is running", NONE_ENDED)
    world.log_file.unlink()
    world.log_file.mkdir()
    refused_before_the_key(world, world.end_key(), "the log", NONE_ENDED)


def test_after_an_end_the_box_enrols_again_once_its_old_key_is_gone(world):
    world.cities.append(tw.city(BOX))
    world.box_says(enabled=True, enrolled=True, gateway=GATEWAY)
    assert world.end_key().code == 0
    held = world.enrol()   # the dead key still lies on the box
    assert held.code == 1 and "holds a key to a Teams gateway already" in held.all and world.codes == {}
    world.box_says(enabled=True, enrolled=False, gateway=GATEWAY)
    run = world.enrol()
    assert run.code == 0 and world.live() == [BOX] and world.cities[0]["credentials"] == 0 and world.cities[0]["id"] != world.cities[1]["id"]


# --- the page beside it --------------------------------------------------------------------------------------------------------------


def test_the_page_has_every_sentence_that_a_run_ends_with():
    page = " ".join((HERE.parent / "ops/teams-code.md").read_text().split())
    for words in ("DONE", "is not ready for a code", "holds a key to a Teams gateway already", "is enrolled already", "No code was made, and the box got no key",
                  "It is not known whether the gateway made a code", "is NOT enrolled", "but the box did not say that it keeps its key", "last notification", "five minutes", "wait two minutes", "default_route", "can still lie in `/tmp`", "speaks to another gateway",
                  "It is not known here whether", "nothing was sent to the box", "more than one box", "do not agree whose box", "another teams-code is running",
                  "not enrolled (its key was ended)", "has no live key for", "it is not plain which enrolment is meant", "It is not known whether the key of", "our own name for it is",
                  "that is a customer's", "a live end names its enrolment", "It was so before this run", "Live enrolments that have to do with this name", "four days", ".config/gc-teams-adapter", "GC_TEAMS_ADAPTER_ENV", "in quotes", "may still be open", "does not have this command yet",
                  "This run ended no key", "has the id", "ends only with a reason",
                  "still has `inbound.json`: wait a whole day, then `enrol`", "does not have it: `enrol` at once", "`end` the new key, delete its file, and wait the day"):
        assert words in page, words
