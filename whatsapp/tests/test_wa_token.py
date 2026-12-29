"""whatsapp/ops/wa-token.py, both acts against the stand-ins of wa_token_world.py. Every key is made up."""
import importlib.util
import json
import re
import shlex
import stat
import time

import pytest

from wa_token_world import APP, ELSE, ELSE_NAME, HIDDEN, KEYS, NEW, NUMBER, OLD, OLD_NAME, PHONE, PROGRAM, REPO, WORD, World, token

PUT = r"PUT /client/v4/.*/secrets"
DEPLOYMENTS = r"GET /client/v4/.*/deployments"
REVOKE, LOOK, READ = r"GET /v26.0/oauth/revoke", r"GET /v26.0/debug_token", rf"GET /v26.0/{NUMBER}"
HAS = "META_ACCESS_TOKEN"
KEY_FILES = {"cloudflare/api-token", "whatsapp/META_APP_SECRET"}
SET_AGAIN = "Then, and after it the test message again"
UNSURE = "It is not sure which token the gateway has now, and until it is, none can be ended."


@pytest.fixture
def world(tmp_path):
    world = World(tmp_path)
    yield world
    world.close()


def done(world):
    """The first act, done well. Gives back the name of the new token's copy."""
    ran = world.set_new()
    assert ran.code == 0, ran.screen
    return re.search(r"SET: whatsapp-gateway has (GATEWAY_TOKEN_\w+)\.", ran.screen)[1]


def no_key_on(*screens):
    for screen in screens:
        for key in (OLD, NEW, ELSE, *KEYS.values()):
            assert key not in screen and key[:20] not in screen and key[-20:] not in screen


def command(ran, before):
    """The command that the screen gives after these words, as one would copy it: the program, and what it is told."""
    program, *args = shlex.split(re.search(rf"^ *{re.escape(before)}: (.*)$", ran.screen, re.M)[1])
    assert program == str(PROGRAM)
    return args


def nothing_set(world, ran, why):
    assert ran.code == 1 and "STOP: " in ran.screen and why in ran.screen, ran.screen
    assert world.secrets[HAS] == OLD and not world.called("^PUT") and not world.copies() and world.state() is None
    assert world.alive() >= {"old"} and not world.called("revoke")
    no_key_on(ran.screen)


# -- the first act -------------------------------------------------------------------------------------


def test_the_new_token_is_set_copied_and_the_test_is_named(world):
    ran = world.set_new()
    assert ran.code == 0, ran.screen
    assert world.secrets[HAS] == NEW and list(world.copies().values()) == [NEW]
    copy, = world.copies()
    assert world.alive() == {"old", "new", "else"}, "the first act ends nothing"
    assert f"The way back stands: {OLD_NAME}, made on 2026-11-10 for the system user 61550000000001, lives and reaches {PHONE}." in ran.screen
    test, = [line for line in ran.screen.splitlines() if line.startswith("TEST NOW: ")]
    assert "wait one minute" in test and PHONE in test
    assert command(ran, "No answer in five minutes, the way back") == ["set", "--held", OLD_NAME]
    assert command(ran, "An answer came, the end of the old one, for good") == ["end", OLD_NAME]
    state = world.state()
    assert state["name"] == copy and state["version"] == world.deployments[0] != "first"


def test_no_key_is_shown_written_down_or_put_on_a_command_line(world):
    first = world.set_new()
    second = world.run("end", OLD_NAME, typed=[WORD])
    assert first.code == second.code == 0, first.screen + second.screen
    # No other program is started, so no key can be on a command line but our own, and that one is refused below.
    assert first.opened == second.opened == KEY_FILES | {f"whatsapp/{OLD_NAME}"}
    no_key_on(first.screen, second.screen, world.left_behind())
    files = {path.name: path for path in world.folder.iterdir()}
    assert set(files) == {"settings.json", "state.json", "lock"}
    for path in files.values():
        assert stat.S_IMODE(path.stat().st_mode) == 0o600


def test_the_vault_has_the_copy_before_the_gateway_has_the_token(world):
    done(world)
    order = [call[0] for call in world.calls if call[0] in ("POST", "PUT")]
    assert order == ["POST", "PUT"]


@pytest.mark.parametrize("change, why", [
    ({"app": "100000000000009"}, "Meta refused debug_token (HTTP 400, 100)"),
    ({"reaches": {}}, f"Meta refused {NUMBER} (HTTP 400, 100)"),
    ({"reaches": {NUMBER: "+1 555-010-0100"}}, f"this token does not reach {PHONE}"),
    ({"valid": False}, "Meta says that this token is dead"),
    ({"expires": 1803744000}, "this token ends on 2027-02-27, and the gateway renews none"),
    ({"scopes": ["whatsapp_business_management"]}, "no permission whatsapp_business_messaging"),
    ({"scopes": ["whatsapp_business_messaging"]}, "no permission whatsapp_business_management"),
    ({"scopes": ["whatsapp_business_management", "whatsapp_business_messaging"]}, "no permission business_management"),
])
def test_a_token_the_gateway_cannot_live_on_is_not_set(world, change, why):
    world.tokens[NEW] = token(**change)
    nothing_set(world, world.set_new(), why)


def test_a_token_that_names_another_app_is_not_set(world):
    about = {"app_id": "100000000000009", "is_valid": True, "expires_at": 0, "scopes": token()["scopes"]}
    world.faults[LOOK] = lambda query, body: (200, {"data": about}) if query["input_token"] == [NEW] else None
    nothing_set(world, world.set_new(), "the new token, which is not set: this token is not of our app")


@pytest.mark.parametrize("word", [{}, {"expires_at": None}, {"expires_at": False}, {"expires_at": ""}, {"expires_at": "0"}])
def test_a_new_token_of_which_meta_does_not_say_that_it_never_ends_is_not_set(world, word):
    about = {"app_id": APP, "is_valid": True, "scopes": token()["scopes"], **word}
    world.faults[LOOK] = lambda query, body: (200, {"data": about}) if query["input_token"] == [NEW] else None
    nothing_set(world, world.set_new(), "the new token, which is not set: Meta does not say that this token never ends")


@pytest.mark.parametrize("answer", [(200, {}), (200, {"data": {}}), (200, {"data": {"is_valid": "yes"}}), (200, "no object"), (500, "no"), (0, "")])
def test_no_clear_word_of_metas_sets_nothing(world, answer):
    world.faults[LOOK] = lambda query, body: answer if query["input_token"] == [NEW] else None
    nothing_set(world, world.set_new(), "the new token, which is not set: Meta ")


@pytest.mark.parametrize("typed, why", [("", "not one key"), ("too short", "not one key"), (NEW + " " + NEW, "not one key"),
                                        ("made0up" + "x" * 60, "is dead"), (OLD, f"that is {OLD_NAME} itself, not a new token")])
def test_what_is_no_new_token_is_not_set(world, typed, why):
    ran = world.set_new(typed)
    nothing_set(world, ran, why)
    assert "x" * 20 not in ran.screen


def test_the_new_token_comes_from_a_prompt_and_from_nowhere_else(world):
    ran = world.run("set", "--way-back", OLD_NAME, terminal=False)
    nothing_set(world, ran, "typed at a hidden prompt")
    for words in (["set", "--way-back", OLD_NAME, NEW], [NEW], ["set", f"--new={NEW}"]):
        ran = world.run(*words)
        assert ran.code == 2 and "STOP: " in ran.screen and world.secrets[HAS] == OLD
        no_key_on(ran.screen)


def test_a_word_of_metas_or_cloudflares_that_repeats_a_key_is_not_shown(world):
    somebody = "made0up" + "z9" * 40
    world.faults[READ] = (400, {"error": {"code": 1, "message": f"bad {OLD} and {somebody} and {KEYS['app']}\n\x1b[2J"}})
    ran = world.run("set", "--way-back", OLD_NAME)
    nothing_set(world, ran, "bad ")
    assert somebody not in ran.screen and "\x1b" not in ran.screen
    world.faults = {PUT: (400, {"success": False, "errors": [{"code": 10215, "message": f"bad {NEW} and {somebody}"}]})}
    ran = world.set_new()
    assert ran.code == 1 and "10215" in ran.screen and somebody not in ran.screen
    no_key_on(ran.screen)


@pytest.mark.parametrize("fault, why", [
    (r"GET /client/v4/.*/secrets", "Cloudflare refused"), (r"GET /api/v3/.*", "the vault refused")])
def test_nobody_types_a_token_when_the_other_sides_do_not_open(world, fault, why):
    world.faults[fault] = (403, {"success": False, "errors": [{"code": 10000, "message": "Authentication error"}]})
    nothing_set(world, world.run("set", "--way-back", OLD_NAME), why)


def test_a_gateway_without_such_a_secret_is_not_the_one(world):
    del world.secrets[HAS]
    ran = world.run("set", "--way-back", OLD_NAME)
    assert ran.code == 1 and f"Cloudflare shows no {HAS} on whatsapp-gateway" in ran.screen and not world.called("^PUT")


def test_a_copy_that_the_vault_did_not_keep_sets_nothing(world):
    world.faults[r"POST /api/v3/.*"] = (200, {"secret": {}})
    nothing_set(world, world.set_new(), "the vault said yes, and does not show the copy")


@pytest.mark.parametrize("lost, why", [("the answer", "the vault did not answer"), ("a yes", "the vault refused POST"), ("the look", "the vault refused GET"),
                                       ("Ctrl-C", "broken off")])
def test_a_copy_that_the_vault_may_have_kept_is_named(world, lost, why):
    def post(query, body):
        name, = [call[2].rsplit("/", 1)[1] for call in world.called("^POST")]
        world.vault[name] = body["secretValue"]
        if lost == "the look":
            world.faults[r"GET /api/v3/.*"] = (500, "no")
        return {"the answer": (0, ""), "a yes": (500, "no"), "the look": (200, {}), "Ctrl-C": None}[lost] or world.ctrl_c()
    world.faults[r"POST /api/v3/.*"] = post
    ran = world.set_new()
    copy, = world.copies()
    assert ran.code == 1 and f"STOP: {why}" in ran.screen and f"A copy of the new token may lie in the vault as {copy}." in ran.screen, ran.screen
    assert "The gateway has the token it had" in ran.screen
    assert world.secrets[HAS] == OLD and not world.called("^PUT") and world.state() is None
    no_key_on(ran.screen)
    world.faults.clear()
    assert world.set_new().code == 0 and world.copies() == {copy: NEW} and world.secrets[HAS] == NEW, "the same token typed again uses that copy"
    world.deploy(OLD)
    assert world.run("set", "--held", copy).code == 0 and world.secrets[HAS] == NEW, "and so does its name, when nobody has the token at hand"
    del world.vault[copy]
    ran = world.run("set", "--held", copy)
    assert ran.code == 1 and f"the vault holds no {copy}" in ran.screen


def test_a_redirect_carries_no_key_away(world):
    world.faults[READ] = (302, "https://graph.facebook.com/elsewhere")
    nothing_set(world, world.run("set", "--way-back", OLD_NAME), "HTTP 302")
    assert not world.called("elsewhere")


def test_ctrl_c_at_the_prompt_sets_nothing(world):
    ran = world.run("set", "--way-back", OLD_NAME, typed=[(HIDDEN[0], "\x03")])
    nothing_set(world, ran, "broken off. The gateway and every token are as they were")


# -- the way back -----------------------------------------------------------------------------------------


def test_without_a_word_on_the_way_back_nothing_begins(world):
    ran = world.run("set")
    assert ran.code == 2 and "--way-back" in ran.screen and "--no-way-back" in ran.screen and not world.calls


@pytest.mark.parametrize("change", [{"valid": False}, {"reaches": {}}, {"app": "100000000000009"}])
def test_an_old_token_that_is_no_way_back_stops_it_before_the_prompt(world, change):
    world.tokens[OLD] = token(**change)
    ran = world.run("set", "--way-back", OLD_NAME)
    assert ran.code == 1 and f"STOP: {OLD_NAME}: " in ran.screen and HIDDEN[0] not in ran.screen
    assert world.secrets[HAS] == OLD and not world.copies()


@pytest.mark.parametrize("name", ["META_ACCESS_TOKEN_nobody", "META_APP_SECRET", "ADMIN_TOKEN", "../cloudflare/api-token", "META_ACCESS_TOKEN/../ADMIN_TOKEN",
                                  "GATEWAY_TOKEN_20260101_000000", "LINE_X_ADMIN"])
def test_only_a_token_that_we_hold_can_be_named(world, name):
    for act in (["set", "--way-back", name], ["set", "--held", name]):
        ran = world.run(*act)
        nothing_set(world, ran, {"META_ACCESS_TOKEN_nobody": "cannot read ", "GATEWAY_TOKEN_20260101_000000": f"the vault holds no {name}"}.get(
            name, "that is no name of a token"))
        assert ran.opened <= KEY_FILES | {"whatsapp/META_ACCESS_TOKEN_nobody"}


def test_no_way_back_is_said_before_the_prompt(world):
    ran = world.set_new(NEW, "--no-way-back")
    assert ran.code == 0 and world.secrets[HAS] == NEW
    assert -1 < ran.screen.find("THERE IS NO WAY BACK") < ran.screen.find(HIDDEN[0])
    assert "set --held" not in ran.screen and " end " not in ran.screen and f"whatsapp/{OLD_NAME}" not in ran.opened
    assert "make another token at Meta" in ran.screen


def test_the_way_back_sets_the_old_one_and_the_new_one_can_then_be_ended(world):
    copy = done(world)
    ran = world.run("set", "--held", OLD_NAME)
    assert ran.code == 0 and world.secrets[HAS] == OLD and world.state()["name"] == OLD_NAME, ran.screen
    assert HIDDEN[0] not in ran.screen and "TEST NOW: " in ran.screen
    assert command(ran, "No answer in five minutes, and another token that we hold lives") == ["set", "--held", "NAME"]
    assert command(ran, "An answer came, the end of the one that is not needed any more, for good") == ["end", "NAME"]
    assert world.copies() == {copy: NEW}, "the copy of the one that failed is needed for its end"
    ran = world.run("end", OLD_NAME, typed=[])
    assert ran.code == 1 and f"{OLD_NAME} is the token that the gateway runs on" in ran.screen and world.alive() == {"old", "new", "else"}
    ran = world.run("end", copy, typed=[WORD])
    assert ran.code == 0 and world.alive() == {"old", "else"}, ran.screen


def test_the_way_back_to_a_key_file_needs_no_vault(world):
    done(world)
    world.faults[r"\w+ /api/v3/.*"] = (401, {"message": "Token expired"})
    ran = world.run("set", "--held", OLD_NAME, vault=None)
    assert ran.code == 0 and world.secrets[HAS] == OLD, ran.screen


def test_a_dead_token_is_no_way_back(world):
    copy = done(world)
    assert world.run("end", OLD_NAME, typed=[WORD]).code == 0
    ran = world.run("set", "--held", OLD_NAME)
    assert ran.code == 1 and f"{OLD_NAME}: Meta says that this token is dead" in ran.screen
    assert world.secrets[HAS] == NEW and world.state()["name"] == copy and len(world.called("^PUT")) == 1


def test_an_old_token_without_the_permission_for_the_end_is_a_way_back(world):
    world.tokens[OLD]["scopes"].remove("business_management")
    done(world)
    ran = world.run("set", "--held", OLD_NAME)
    assert ran.code == 0 and world.secrets[HAS] == OLD, ran.screen


def test_an_old_token_that_ends_some_day_is_a_way_back_until_then(world):
    world.tokens[OLD]["expires"] = 1803744000
    ran = world.set_new()
    assert ran.code == 0 and f"{OLD_NAME}, made on 2026-11-10 for the system user 61550000000001, ends by itself on 2027-02-27, lives" in ran.screen
    ran = world.run("set", "--held", OLD_NAME)
    assert ran.code == 0 and world.secrets[HAS] == OLD and "ends by itself on 2027-02-27" in ran.screen


# -- a broken-off act ---------------------------------------------------------------------------------------


@pytest.mark.parametrize("fault, took", [((500, "no"), False), ((0, ""), False), ((0, ""), True)])
def test_a_call_without_a_clear_answer_leaves_every_token_alive(world, fault, took):
    def put(query, body):
        if took:
            world.secrets[body["name"]] = body["text"]
        return fault
    world.faults[PUT] = put
    ran = world.set_new()
    copy, = world.copies()
    assert ran.code == 1 and UNSURE in ran.screen and "TEST NOW" not in ran.screen
    assert command(ran, "Back") == ["set", "--held", OLD_NAME]
    again = command(ran, "Once more")
    for name in (OLD_NAME, copy, ELSE_NAME):
        ran = world.run("end", name)
        assert ran.code == 1 and "broken off" in ran.screen and command(ran, "First") == again and not world.called("revoke")
    world.faults.clear()
    ran = world.run(*again)
    assert ran.code == 0 and world.secrets[HAS] == NEW and world.state()["version"] == world.deployments[0] and world.copies() == {copy: NEW}


def test_ctrl_c_during_the_call_is_not_told_as_nothing_done(world):
    world.faults[PUT] = lambda query, body: world.secrets.update({HAS: body["text"]}) or world.ctrl_c()
    ran = world.set_new()
    assert ran.code == 1 and f"STOP: broken off. {UNSURE}" in ran.screen and world.state()["version"] is None
    assert "as they were" not in ran.screen


def test_a_yes_without_a_new_version_is_not_believed(world):
    world.faults[PUT] = (200, {"success": True, "errors": [], "result": {"name": HAS, "type": "secret_text"}})
    ran = world.set_new()
    assert ran.code == 1 and "shows no new version of the gateway" in ran.screen and world.state()["version"] is None


def test_a_new_version_may_take_a_moment(world):
    late = iter([None, *[(200, {"success": True, "result": {"deployments": [{"id": "first"}]}})] * 3])
    world.faults[DEPLOYMENTS] = lambda query, body: next(late, None)
    done(world)
    assert len(world.called("/deployments$")) == 5


def test_an_act_that_is_killed_in_the_middle_of_the_call_is_not_sure(world):
    seen = []
    world.faults[PUT] = lambda query, body: seen.append(world.state()) or (0, "")
    world.set_new()
    assert seen[0]["version"] is None and seen[0]["name"] in world.copies()


def test_the_same_token_typed_again_makes_no_second_copy(world):
    copy = done(world)
    ran = world.set_new()
    assert ran.code == 0 and list(world.copies()) == [copy]


def test_two_at_once_are_refused(world):
    import fcntl
    with open(world.folder / "lock", "w") as file:
        fcntl.flock(file, fcntl.LOCK_EX)
        nothing_set(world, world.run("set", "--way-back", OLD_NAME), "another wa-token is running")
        nothing_set(world, world.run("end", OLD_NAME), "another wa-token is running")


# -- the second act ------------------------------------------------------------------------------------------


def test_the_end_of_one_old_token_leaves_the_others_alive(world):
    copy = done(world)
    ran = world.run("end", OLD_NAME, typed=[WORD])
    assert ran.code == 0 and world.alive() == {"new", "else"}, ran.screen
    assert "cannot be taken back" in ran.screen.split("> ")[0]
    assert f"To be ended:         {OLD_NAME}, made on 2026-11-10" in ran.screen and f"The gateway runs on: {copy}, made on 2026-12-29" in ran.screen
    assert f"ENDED: {OLD_NAME} is dead, and {copy} lives and reaches {PHONE}." in ran.screen
    assert "DIFFERENT" not in ran.screen
    assert world.run("end", ELSE_NAME, typed=[WORD]).code == 0 and world.alive() == {"new"}
    assert world.secrets[HAS] == NEW


def test_a_message_from_before_the_new_version_does_not_count(world):
    done(world)
    since = world.state()["at"] + 60
    ran = world.run("end", OLD_NAME, typed=[(WORD[0], "no\n")])
    shown = time.mktime(time.strptime(re.search(r"written after (.{19}) by this Mac's clock", ran.screen)[1], "%Y-%m-%d %H:%M:%S"))
    assert shown == since


def test_after_another_version_of_the_gateway_nothing_is_ended(world):
    copy = done(world)
    world.deploy(NEW)
    ran = world.run("end", OLD_NAME)
    assert ran.code == 1 and f"STOP: nothing was ended. The gateway got another version since {copy} was set" in ran.screen and not world.called("revoke")
    assert world.run(*command(ran, SET_AGAIN)).code == 0 and world.secrets[HAS] == NEW
    assert world.run("end", OLD_NAME, typed=[WORD]).code == 0 and world.alive() == {"new", "else"}


@pytest.mark.parametrize("change, why", [
    (lambda w: w.rollback(), "The gateway got another version since "), (lambda w: w.deploy(NEW), "The gateway got another version since "),
    (lambda w: w.faults.update({DEPLOYMENTS: (0, "")}), "Cloudflare did not answer"), (lambda w: w.faults.update({DEPLOYMENTS: (500, "no")}), "Cloudflare refused")])
def test_what_happens_to_the_gateway_while_the_word_is_waited_for_ends_nothing(world, change, why):
    done(world)
    ran = world.run("end", OLD_NAME, typed=[(WORD[0], lambda: change(world) or WORD[1])])
    assert ran.code == 1 and f"STOP: nothing was ended. {why}" in ran.screen, ran.screen
    assert not world.called("revoke") and world.alive() == {"old", "new", "else"}


def test_ctrl_c_during_the_look_after_the_word_ends_nothing(world):
    done(world)
    ran = world.run("end", OLD_NAME, typed=[(WORD[0], lambda: world.faults.update({DEPLOYMENTS: lambda query, body: world.ctrl_c()}) or WORD[1])])
    assert ran.code == 1 and "broken off. The gateway and every token are as they were" in ran.screen and not world.called("revoke")


@pytest.mark.parametrize("ended", [False, True])
@pytest.mark.parametrize("code", [10214, 10215])
def test_after_a_rollback_it_names_the_one_way_that_cloudflare_leaves(world, ended, code):
    copy = done(world)
    if ended:
        assert world.run("end", OLD_NAME, typed=[WORD]).code == 0
    world.rollback()
    world.faults[PUT] = lambda query, body: (400, {"success": False, "errors": [{"code": code, "message": "no"}]}) if world.rolled_back else None
    ran = world.run("end", ELSE_NAME if ended else OLD_NAME)
    assert ran.code == 1 and "The gateway got another version" in ran.screen
    deploy = "After a rollback, or when nobody knows: first deploy the commit that should run, with `wrangler deploy` and not with `wrangler rollback`"
    assert -1 < ran.screen.find(deploy) < ran.screen.find("set --held")
    ran = world.run(*command(ran, SET_AGAIN))   # who leaves the deploy out is told once more
    assert ran.code == 1 and "an older version of the gateway answers than the newest" in ran.screen and world.secrets[HAS] == OLD
    assert f"when that one is dead, {PHONE} is silent now" in ran.screen
    assert "with `wrangler deploy` and not with `wrangler rollback`" in ran.screen and "Once more" not in ran.screen and "not sure" not in ran.screen
    assert world.run("end", ELSE_NAME).code == 1 and "else" in world.alive()
    world.deploy(OLD)   # the newest version answers again, and may still have the wrong token
    assert command(ran, "Then") == ["set", "--held", copy]
    assert world.run(*command(ran, "Then")).code == 0 and world.secrets[HAS] == NEW
    assert world.run("end", OLD_NAME, typed=[] if ended else [WORD]).code == 0 and world.alive() == {"new", "else"}


def test_the_token_that_was_set_is_never_ended(world):
    copy = done(world)
    world.write(world.keys / "whatsapp/META_ACCESS_TOKEN_mixed_up", NEW + "\n")
    for name in (copy, "META_ACCESS_TOKEN_mixed_up"):
        ran = world.run("end", name)
        assert ran.code == 1 and f"{name} is the token that the gateway runs on. It is not ended" in ran.screen
    assert not world.called("revoke") and world.alive() == {"old", "new", "else"}


def test_nothing_is_ended_before_a_token_was_set(world):
    ran = world.run("end", OLD_NAME)
    assert ran.code == 1 and "no token was set by this program yet" in ran.screen and not world.calls


@pytest.mark.parametrize("typed", ["\n", "yes\n", "\x04", "\x03"])
def test_without_the_word_nothing_is_ended(world, typed):
    done(world)
    ran = world.run("end", OLD_NAME, typed=[(WORD[0], typed)])
    assert ran.code == 1 and "STOP: " in ran.screen and not world.called("revoke") and world.alive() == {"old", "new", "else"}


def test_the_word_is_a_persons(world):
    done(world)
    ran = world.run("end", OLD_NAME, terminal=False)
    assert ran.code == 1 and "a person says the word" in ran.screen and not world.called("revoke")


@pytest.mark.parametrize("change, why", [({"valid": False}, "dead"), ({"reaches": {}}, "refused")])
def test_nothing_is_ended_while_the_new_one_is_not_well(world, change, why):
    done(world)
    world.tokens[NEW].update(change)
    ran = world.run("end", OLD_NAME)
    assert ran.code == 1 and why in ran.screen and f"{PHONE} MAY BE SILENT NOW" in ran.screen and "STOP: nothing was ended. " in ran.screen
    assert not world.called("revoke") and "old" in world.alive()


def test_a_line_that_is_down_is_no_alarm(world):
    done(world)
    world.faults[LOOK] = (0, "")
    ran = world.run("end", OLD_NAME)
    assert ran.code == 1 and "STOP: nothing was ended. " in ran.screen and "Meta did not answer. So it is not known here" in ran.screen
    assert "SILENT" not in ran.screen and not world.called("revoke")


def test_a_line_that_goes_down_after_the_end_is_told_as_that(world):
    done(world)
    world.faults[REVOKE] = lambda query, body: world.tokens[OLD].update(valid=False) or world.faults.update({LOOK: (0, "")})
    ran = world.run("end", OLD_NAME, typed=[WORD])
    assert ran.code == 1 and "So it is not known here whether that token lives" in ran.screen and "nothing was ended" not in ran.screen
    assert command(ran, "No answer, and an old token still lives") == ["set", "--held", "NAME"]
    del world.faults[LOOK]
    ran = world.run(*command(ran, f"Whether {OLD_NAME} is dead now"))
    assert ran.code == 0 and f"{OLD_NAME} is dead already" in ran.screen


@pytest.mark.parametrize("look", [(0, ""), (500, "no"), (200, {"data": {}})])
@pytest.mark.parametrize("ended", [True, False])
def test_when_nothing_is_heard_of_the_old_one_after_the_call_it_says_what_is_known(world, look, ended):
    copy = done(world)

    def revoke(query, body):
        world.faults[LOOK] = lambda query, body: look if query["input_token"] == [OLD] else None
        world.tokens[OLD]["valid"] = not ended
        return (200, {"success": "true"}) if ended else (400, {"error": {"code": 100, "message": "Invalid parameter"}})
    world.faults[REVOKE] = revoke
    ran = world.run("end", OLD_NAME, typed=[WORD])
    assert ran.code == 1 and f"STOP: Meta was asked to end {OLD_NAME}, and " in ran.screen and f"It is not known here whether {OLD_NAME} is dead now" in ran.screen, ran.screen
    assert f"{copy} lives and reaches {PHONE}" in ran.screen and "ENDED" not in ran.screen and "SILENT" not in ran.screen
    assert ("Meta refused revoke (HTTP 400, 100) Invalid parameter" in ran.screen) is not ended
    world.faults.clear()
    assert command(ran, "This says it") == ["end", OLD_NAME]
    ran = world.run(*command(ran, "This says it"), typed=[] if ended else [WORD])
    assert ran.code == 0 and f"{OLD_NAME} is dead" in ran.screen and world.alive() == {"new", "else"}


def test_nothing_is_ended_when_the_copy_is_not_what_was_set(world):
    copy = done(world)
    world.vault[copy] = ELSE
    ran = world.run("end", OLD_NAME)
    assert ran.code == 1 and f"{copy} no longer holds the token that was set" in ran.screen and not world.called("revoke")


def test_a_token_of_another_app_or_a_dead_one_is_not_ended(world):
    done(world)
    world.tokens[ELSE] = token(app="100000000000009")
    ran = world.run("end", ELSE_NAME)
    assert ran.code == 1 and "STOP: nothing was ended. Meta refused debug_token" in ran.screen
    world.tokens[ELSE] = token(valid=False)
    ran = world.run("end", ELSE_NAME)
    assert ran.code == 0 and f"{ELSE_NAME} is dead already, and GATEWAY_TOKEN_" in ran.screen
    about = {"app_id": "100000000000009", "is_valid": True}
    world.faults[LOOK] = lambda query, body: (200, {"data": about}) if query["input_token"] == [ELSE] else None
    ran = world.run("end", ELSE_NAME)
    assert ran.code == 1 and "not of our app" in ran.screen and not world.called("revoke")


def test_another_system_users_token_is_pointed_out_before_the_word(world):
    done(world)
    world.tokens[ELSE]["user"] = "61550000000002"
    ran = world.run("end", ELSE_NAME, typed=[(WORD[0], "no\n")])
    assert "DIFFERENT system users" in ran.screen.split("> ")[0] and "else" in world.alive()


@pytest.mark.parametrize("answer", [(400, {"error": {"code": 100, "message": "Invalid parameter"}}), (200, {"success": False}), (200, {}), (0, "")])
def test_a_refusal_of_metas_is_told_and_the_old_one_still_lives(world, answer):
    copy = done(world)
    world.faults[REVOKE] = answer
    ran = world.run("end", OLD_NAME, typed=[WORD])
    assert ran.code == 1 and f"STOP: {OLD_NAME} still lives: Meta " in ran.screen and "ENDED" not in ran.screen
    assert world.alive() == {"old", "new", "else"} and world.state()["name"] == copy


def test_a_yes_of_metas_is_not_believed_while_the_old_one_lives(world):
    done(world)
    world.faults[REVOKE] = (200, {"success": "true"})
    ran = world.run("end", OLD_NAME, typed=[WORD])
    assert ran.code == 1 and f"{OLD_NAME} still lives, although Meta said yes" in ran.screen


def test_a_call_that_was_done_without_an_answer_counts_by_what_meta_shows(world):
    done(world)
    world.faults[REVOKE] = lambda query, body: world.tokens[OLD].update(valid=False) or (0, "")
    ran = world.run("end", OLD_NAME, typed=[WORD])
    assert ran.code == 0 and f"ENDED: {OLD_NAME} is dead" in ran.screen


def test_ctrl_c_during_the_end_is_not_told_as_nothing_done(world):
    done(world)
    world.faults[REVOKE] = lambda query, body: world.tokens[OLD].update(valid=False) or world.ctrl_c()
    ran = world.run("end", OLD_NAME, typed=[WORD])
    assert ran.code == 1 and f"It is not known here whether {OLD_NAME} is dead now" in ran.screen and "as they were" not in ran.screen
    ran = world.run(*command(ran, "This says it"))
    assert ran.code == 0 and f"{OLD_NAME} is dead already" in ran.screen


@pytest.mark.parametrize("broken_off", [False, True])
def test_when_the_new_one_dies_with_the_old_one_it_says_so_loudly(world, broken_off):
    copy = done(world)
    world.faults[REVOKE] = lambda query, body: [known.update(valid=False) for known in world.tokens.values()] and (
        world.ctrl_c() if broken_off else (200, {"success": "true"}))
    ran = world.run("end", OLD_NAME, typed=[WORD])
    if broken_off:   # then the next look has to say it
        ran = world.run("end", OLD_NAME)
    assert ran.code == 1 and f"{copy}: Meta says that this token is dead. {PHONE} MAY BE SILENT NOW." in ran.screen
    assert ("nothing was ended" in ran.screen) is broken_off
    assert command(ran, "No answer, and an old token still lives") == ["set", "--held", "NAME"]
    assert "set --no-way-back" in ran.screen and "ENDED" not in ran.screen and "dead already" not in ran.screen


def test_the_call_ends_the_one_that_was_named_and_the_live_one_makes_it(world):
    done(world)
    asked = []
    world.faults[REVOKE] = lambda query, body: asked.append(query)
    assert world.run("end", OLD_NAME, typed=[WORD]).code == 0
    assert asked == [{"client_id": [APP], "client_secret": [KEYS["app"]], "revoke_token": [OLD], "access_token": [NEW]}]


# -- the program itself -----------------------------------------------------------------------------------------


@pytest.mark.parametrize("name, value", [("cloudflare_account", "x"), ("meta_app_id", ""), ("phone_number_id", "+1"), ("dynasty_number", "none"), ("vault_folder", "x"),
                                         ("meta_app_id", int(APP)), ("phone_number_id", int(NUMBER)), ("vault_project", None)])
def test_settings_that_are_wrong_stop_it_before_a_key_is_opened(world, name, value):
    world.write(world.folder / "settings.json", json.dumps({**world.settings, name: value}))
    ran = world.run("set", "--way-back", OLD_NAME)
    assert ran.code == 1 and f"settings.json: {name} is missing or wrong" in ran.screen and not ran.opened and not world.calls
    assert "a number too stands in quotes" in ran.screen


@pytest.mark.parametrize("break_it, why", [
    (lambda w: (w.folder / "settings.json").unlink(), "is missing"),
    (lambda w: (w.folder / "settings.json").chmod(0o644), "must have the mode 600"),
    (lambda w: w.write(w.folder / "settings.json", "[]"), "cannot be read as it should be"),
    (lambda w: (w.keys / "whatsapp/META_APP_SECRET").chmod(0o640), "only you can read"),
    (lambda w: w.write(w.keys / "whatsapp/META_APP_SECRET", "a b c d e f g h i j k l"), "is not one key")])
def test_files_that_are_not_as_they_should_be_stop_it(world, break_it, why):
    break_it(world)
    nothing_set(world, world.run("set", "--way-back", OLD_NAME), why)


@pytest.mark.parametrize("text", ["{}", "[]", '{"name": "x", "sum": "y", "at": 1}', '{"name": "x", "sum": "y", "version": true, "at": 1}'])
def test_a_damaged_state_ends_nothing(world, text):
    done(world)
    world.write(world.folder / "state.json", text)
    ran = world.run("end", OLD_NAME)
    assert ran.code == 1 and "state.json" in ran.screen and not world.called("revoke")


def test_it_wants_the_vaults_sign_in(world):
    nothing_set(world, world.run("set", "--way-back", OLD_NAME, vault=None), "no sign-in at the vault")


def test_a_fault_of_its_own_shows_its_kind_and_not_its_words(world, monkeypatch):
    broken = world.home / "wa-token.py"
    broken.write_text(PROGRAM.read_text().replace("about = self.look(token)", "about = self.look(token); raise ValueError(token)", 1))
    monkeypatch.setattr("wa_token_world.PROGRAM", broken)
    ran = world.run("set", "--way-back", OLD_NAME)
    nothing_set(world, ran, "a fault in this program itself (ValueError, line ")


def test_each_sieve_holds_alone(capsys):
    spec = importlib.util.spec_from_file_location("wa_token", PROGRAM)
    wa_token = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(wa_token)
    wa_token.hide("our!short!key")
    wa_token.say("it is our!short!key.")
    assert capsys.readouterr().out == "it is (a key).\n"
    assert wa_token.foreign("a our!short!key b " + "x" * 24 + "\x1b c") == "a (a key) b (...)  c"
    assert wa_token.foreign("It isn't deployed.") == "It isn't deployed", "the sentence around it has a full stop of its own"


def test_the_help_names_the_trap_the_way_back_and_every_key(world):
    ran = world.run("--help")
    assert ran.code == 0 and not world.calls and not ran.opened
    for words in ('the button "Revoke tokens" at Meta ends EVERY token', "THE WAY BACK", "there is no way back", "cloudflare/api-token", "META_APP_SECRET", "INFISICAL_TOKEN"):
        assert words in ran.screen


def test_it_speaks_the_gateways_own_version_of_metas_api():
    version = re.search(r'^GRAPH_VERSION = "(v[\d.]+)"$', (REPO / "whatsapp/gateway/wrangler.toml").read_text(), re.M)[1]
    assert f'META = "https://graph.facebook.com/{version}"' in PROGRAM.read_text()
