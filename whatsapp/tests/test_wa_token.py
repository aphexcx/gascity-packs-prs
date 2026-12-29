"""whatsapp/ops/wa-token.py, both acts against the stand-ins of wa_token_world.py. Every key is made up."""
import importlib.util
import json
import re
import stat

import pytest

from wa_token_world import APP, ELSE, ELSE_NAME, HIDDEN, KEYS, NEW, NUMBER, OLD, OLD_NAME, PHONE, PROGRAM, REPO, WORD, World, token

PUT = r"PUT /client/v4/.*/secrets"
DEPLOYMENTS = r"GET /client/v4/.*/deployments"
REVOKE, LOOK, READ = r"GET /v26.0/oauth/revoke", r"GET /v26.0/debug_token", rf"GET /v26.0/{NUMBER}"
HAS = "META_ACCESS_TOKEN"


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
    assert f"wa-token set --held {OLD_NAME}" in ran.screen and f"wa-token end {OLD_NAME}" in ran.screen
    state = world.state()
    assert state["name"] == copy and state["sure"] is True


def test_no_key_is_shown_written_down_or_put_on_a_command_line(world):
    first = world.set_new()
    second = world.run("end", OLD_NAME, typed=[WORD])
    assert first.code == second.code == 0, first.screen + second.screen
    no_key_on(first.screen, second.screen, " ".join(first.argv + second.argv))
    assert first.opened == second.opened | {"cloudflare/api-token"} == {"cloudflare/api-token", "whatsapp/META_APP_SECRET", f"whatsapp/{OLD_NAME}"}
    files = {path.name: path for path in world.folder.iterdir()}
    assert set(files) == {"settings.json", "state.json", "lock"}
    for path in files.values():
        assert stat.S_IMODE(path.stat().st_mode) == 0o600
        no_key_on(path.read_text())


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
])
def test_a_token_the_gateway_cannot_live_on_is_not_set(world, change, why):
    world.tokens[NEW] = token(**change)
    nothing_set(world, world.set_new(), why)


def test_a_token_that_names_another_app_is_not_set(world):
    about = {"app_id": "100000000000009", "is_valid": True, "expires_at": 0, "scopes": token()["scopes"]}
    world.faults[LOOK] = lambda query, body: (200, {"data": about}) if query["input_token"] == [NEW] else None
    nothing_set(world, world.set_new(), "the new token: this token is not of our app")


@pytest.mark.parametrize("answer", [(200, {}), (200, {"data": {}}), (200, {"data": {"is_valid": "yes"}}), (200, "no object"), (500, "no"), (0, "")])
def test_no_clear_word_of_metas_sets_nothing(world, answer):
    world.faults[LOOK] = lambda query, body: answer if query["input_token"] == [NEW] else None
    nothing_set(world, world.set_new(), "the new token: Meta ")


@pytest.mark.parametrize("typed, why", [("", "not one key"), ("too short", "not one key"), (NEW + " " + NEW, "not one key"),
                                        ("EAA" + "x" * 60, "is dead"), (OLD, f"that is {OLD_NAME} itself, not a new token")])
def test_what_is_no_new_token_is_not_set(world, typed, why):
    ran = world.set_new(typed)
    nothing_set(world, ran, why)
    assert "x" * 20 not in ran.screen


def test_the_new_token_comes_from_a_prompt_and_from_nowhere_else(world):
    ran = world.run("set", "--way-back", OLD_NAME, terminal=False)
    nothing_set(world, ran, "typed at a hidden prompt")
    ran = world.run("set", "--way-back", OLD_NAME, NEW)
    assert ran.code == 2 and world.secrets[HAS] == OLD


def test_a_word_of_metas_or_cloudflares_that_repeats_a_key_is_not_shown(world):
    somebody = "EAA" + "z9" * 40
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
    nothing_set(world, world.set_new(), "the vault did not keep the copy")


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
        nothing_set(world, ran, "cannot read " if name == "META_ACCESS_TOKEN_nobody" else "neither a key file nor the vault holds a token of that name")
        assert ran.opened <= {"cloudflare/api-token", "whatsapp/META_APP_SECRET", "whatsapp/META_ACCESS_TOKEN_nobody"}


def test_no_way_back_is_said_before_the_prompt(world):
    ran = world.set_new(NEW, "--no-way-back")
    assert ran.code == 0 and world.secrets[HAS] == NEW
    assert -1 < ran.screen.find("THERE IS NO WAY BACK") < ran.screen.find(HIDDEN[0])
    assert "set --held" not in ran.screen and f"whatsapp/{OLD_NAME}" not in ran.opened


def test_the_way_back_sets_the_old_one_and_the_new_one_can_then_be_ended(world):
    copy = done(world)
    ran = world.run("set", "--held", OLD_NAME)
    assert ran.code == 0 and world.secrets[HAS] == OLD and world.state()["name"] == OLD_NAME, ran.screen
    assert HIDDEN[0] not in ran.screen and "TEST NOW: " in ran.screen
    assert world.copies() == {copy: NEW}, "the copy of the one that failed is needed for its end"
    ran = world.run("end", OLD_NAME, typed=[])
    assert ran.code == 1 and f"{OLD_NAME} is the token that the gateway runs on" in ran.screen and world.alive() == {"old", "new", "else"}
    ran = world.run("end", copy, typed=[WORD])
    assert ran.code == 0 and world.alive() == {"old", "else"}, ran.screen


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
    assert ran.code == 1 and "It is not sure which token the gateway has now" in ran.screen and "TEST NOW" not in ran.screen
    assert f"wa-token set --held {copy}" in ran.screen and f"wa-token set --held {OLD_NAME}" in ran.screen
    for name in (OLD_NAME, copy, ELSE_NAME):
        ran = world.run("end", name)
        assert ran.code == 1 and "broken off" in ran.screen and f"wa-token set --held {copy}" in ran.screen and not world.called("revoke")
    world.faults.clear()
    ran = world.run("set", "--held", copy)
    assert ran.code == 0 and world.secrets[HAS] == NEW and world.state()["sure"] is True and world.copies() == {copy: NEW}


def test_a_yes_without_a_new_version_is_not_believed(world):
    world.faults[PUT] = (200, {"success": True, "errors": [], "result": {"name": HAS, "type": "secret_text"}})
    ran = world.set_new()
    assert ran.code == 1 and "shows no new version of the gateway" in ran.screen and world.state()["sure"] is False


def test_a_new_version_may_take_a_moment(world):
    late = iter([None, *[(200, {"success": True, "result": {"deployments": [{"id": "first"}]}})] * 3])
    world.faults[DEPLOYMENTS] = lambda query, body: next(late, None)
    done(world)
    assert len(world.called("/deployments$")) == 5


def test_an_act_that_is_killed_in_the_middle_of_the_call_is_not_sure(world):
    seen = []
    world.faults[PUT] = lambda query, body: seen.append(world.state()) or (0, "")
    world.set_new()
    assert seen[0]["sure"] is False and seen[0]["name"] in world.copies()


def test_the_same_token_typed_again_makes_no_second_copy(world):
    copy = done(world)
    ran = world.set_new()
    assert ran.code == 0 and list(world.copies()) == [copy]


def test_two_at_once_are_refused(world):
    import fcntl
    with open(world.folder / "lock", "w") as file:
        fcntl.flock(file, fcntl.LOCK_EX)
        nothing_set(world, world.run("set", "--way-back", OLD_NAME), "another wa-token is running")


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
    assert ran.code == 1 and why in ran.screen and not world.called("revoke") and "old" in world.alive()


def test_nothing_is_ended_when_the_copy_is_not_what_was_set(world):
    copy = done(world)
    world.vault[copy] = ELSE
    ran = world.run("end", OLD_NAME)
    assert ran.code == 1 and f"{copy} no longer holds the token that was set" in ran.screen and not world.called("revoke")


def test_a_token_of_another_app_or_a_dead_one_is_not_ended(world):
    done(world)
    world.tokens[ELSE] = token(app="100000000000009")
    ran = world.run("end", ELSE_NAME)
    assert ran.code == 1 and "STOP: Meta refused debug_token" in ran.screen
    world.tokens[ELSE] = token(valid=False)
    ran = world.run("end", ELSE_NAME)
    assert ran.code == 0 and f"{ELSE_NAME} is dead already" in ran.screen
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


def test_when_the_new_one_dies_with_the_old_one_it_says_so_loudly(world):
    copy = done(world)
    world.faults[REVOKE] = lambda query, body: [known.update(valid=False) for known in world.tokens.values()] and (200, {"success": "true"})
    ran = world.run("end", OLD_NAME, typed=[WORD])
    assert ran.code == 1 and f"STOP: {copy}: Meta says that this token is dead. {PHONE} MAY BE SILENT NOW." in ran.screen
    assert "wa-token set --no-way-back" in ran.screen and "ENDED" not in ran.screen


def test_the_call_ends_the_one_that_was_named_and_the_live_one_makes_it(world):
    done(world)
    asked = []
    world.faults[REVOKE] = lambda query, body: asked.append(query)
    assert world.run("end", OLD_NAME, typed=[WORD]).code == 0
    assert asked == [{"client_id": [APP], "client_secret": [KEYS["app"]], "revoke_token": [OLD], "access_token": [NEW]}]


# -- the program itself -----------------------------------------------------------------------------------------


@pytest.mark.parametrize("name, value", [("cloudflare_account", "x"), ("meta_app_id", ""), ("phone_number_id", "+1"), ("dynasty_number", "none"), ("vault_folder", "x")])
def test_settings_that_are_wrong_stop_it_before_a_key_is_opened(world, name, value):
    world.write(world.folder / "settings.json", json.dumps({**world.settings, name: value}))
    ran = world.run("set", "--way-back", OLD_NAME)
    assert ran.code == 1 and f"settings.json: {name} is missing or wrong" in ran.screen and not ran.opened and not world.calls


@pytest.mark.parametrize("break_it, why", [
    (lambda w: (w.folder / "settings.json").unlink(), "is missing"),
    (lambda w: (w.folder / "settings.json").chmod(0o644), "must have the mode 600"),
    (lambda w: w.write(w.folder / "settings.json", "[]"), "cannot be read as it should be"),
    (lambda w: (w.keys / "whatsapp/META_APP_SECRET").chmod(0o640), "only you can read"),
    (lambda w: w.write(w.keys / "whatsapp/META_APP_SECRET", "a b c d e f g h i j k l"), "is not one key")])
def test_files_that_are_not_as_they_should_be_stop_it(world, break_it, why):
    break_it(world)
    nothing_set(world, world.run("set", "--way-back", OLD_NAME), why)


@pytest.mark.parametrize("text", ["{}", "[]", '{"name": "x", "sum": "y", "sure": "yes", "at": "z"}'])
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


def test_the_help_names_the_trap_the_way_back_and_every_key(world):
    ran = world.run("--help")
    assert ran.code == 0 and not world.calls and not ran.opened
    for words in ('the button "Revoke tokens" at Meta ends EVERY token', "THE WAY BACK", "there is no way back", "cloudflare/api-token", "META_APP_SECRET", "INFISICAL_TOKEN"):
        assert words in ran.screen


def test_it_speaks_the_gateways_own_version_of_metas_api():
    version = re.search(r'^GRAPH_VERSION = "(v[\d.]+)"$', (REPO / "whatsapp/gateway/wrangler.toml").read_text(), re.M)[1]
    assert f'META = "https://graph.facebook.com/{version}"' in PROGRAM.read_text()
