"""Which account a gc gchat command is for, in a city with one account and with two."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import time
import tomllib
import unittest

from test_commands import PACK, ProxyFixture

SECOND = PACK.parent / "gchat-2"
TOLD_BY_ONE = "spaces/both/messages/told-by-one.x"
TOLD_BY_TWO = "spaces/both/messages/told-by-two.x"
SENT = {"delivered": True, "recorded": True}


class TwoAccountsFixture(ProxyFixture):
    def setUp(self):
        super().setUp()
        self.city = self.root / "examplecity"
        self.shared = self.city / ".gc/gchat-accounts"
        self.env["GC_CITY_PATH"] = str(self.city)
        for service in ("gchat", "gchat-2"):
            (self.city / ".gc/services" / service / "secrets").mkdir(parents=True)

    def two(self):
        (self.shared / "told/both").mkdir(parents=True)
        self.announce("gchat", "one", ["spaces/both", "spaces/only-one"])
        self.announce("gchat-2", "two", ["spaces/both", "spaces/only-two"])
        (self.shared / "told/both/told-by-one.x").write_text("gchat")
        (self.shared / "told/both/told-by-two.x").write_text("gchat-2")
        for service in ("gchat", "gchat-2"):
            for route in ("commands/publish", "commands/upload"):
                self.responses[f"{self.prefix}/svc/{service}/{route}"] = (200, SENT)

    def announce(self, service, account, spaces, idle=None, minutes=0):
        file = self.shared / f"{service}.json"
        file.write_text(json.dumps({"service": service, "account": account, "user_id": "users/1", "subscription": "s", "spaces": spaces}
                                   | ({"idle": idle} if idle else {})))
        said = time.time() - 60 * minutes
        os.utime(file, (said, said))

    def went_to(self, result):
        """The service that got the one request of a command."""
        self.assertEqual(len(self.requests), 1, result.stderr)
        path = self.requests.pop()[1]
        return path.removeprefix(self.prefix + "/svc/").split("/")[0]


class PickTest(TwoAccountsFixture):
    def test_every_verb_takes_the_account(self):
        self.two()
        upload = self.root / "file"
        upload.write_text("x")
        verbs = {
            "publish": ("--conversation-id", "spaces/both", "--body", "x"),
            "reply-current": ("--to", TOLD_BY_ONE, "--body", "x"),
            "upload": ("--conversation-id", "spaces/both", "--file", str(upload)),
            "react": ("--message", TOLD_BY_ONE, "--emoji", "x"),
            "read": ("--space", "spaces/both"),
            "spaces": (), "owners": (), "state": ("reset",), "status": ("--json",),
            "join": ("--space", "spaces/both"), "resolve": (TOLD_BY_ONE, "--accept"),
        }
        others = {"auth", "stopwatch"}  # no request; tested below
        self.assertEqual({p.parent.name for p in (PACK / "commands").glob("*/command.toml")}, set(verbs) | others)
        for verb, args in verbs.items():
            for account, service in (("one", "gchat"), ("two", "gchat-2")):
                with self.subTest(verb=verb, account=account):
                    result = self.run_command(verb, "--account", account, *args)
                    self.assertEqual(self.went_to(result), service, result.stderr)
                    self.assertEqual(result.stderr.count("this is about the account"), 0)
            with self.subTest(verb=verb, account="unknown"):
                result = self.run_command(verb, "--account", "three", *args)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("no Google Chat account is called three here; the accounts are: one, two", result.stderr)
                self.assertEqual(self.requests, [])

    def test_an_answer_goes_out_by_the_account_its_message_came_in_by(self):
        self.two()
        for message, service in ((TOLD_BY_ONE, "gchat"), (TOLD_BY_TWO, "gchat-2")):
            for form in (message, "gchat:" + message, message + "#deleted", message + "#updated#2026-12-24T10:00:00Z",
                         message + "/reactions/r#created"):
                with self.subTest(form=form):
                    result = self.run_command("reply-current", "--to", form, "--body", "x")
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(self.went_to(result), service)
            with self.subTest(react=message):
                self.assertEqual(self.went_to(self.run_command("react", "--message", message, "--emoji", "x")), service)

    def test_a_send_to_a_space_of_one_account_needs_no_name(self):
        self.two()
        for space, service in (("spaces/only-one", "gchat"), ("spaces/only-two", "gchat-2")):
            for args in (("--conversation-id", space), ("--to", space + "/messages/never-told")):
                with self.subTest(args=args):
                    self.assertEqual(self.went_to(self.run_command("publish", *args, "--body", "x")), service)

    def test_a_send_that_could_mean_two_is_refused_with_both_names(self):
        self.two()
        upload = self.root / "file"
        upload.write_text("x")
        for verb, *args in (
            ("publish", "--conversation-id", "spaces/both", "--body", "x"),
            ("publish", "--conversation-id", "spaces/neither", "--body", "x"),
            ("upload", "--conversation-id", "spaces/both", "--file", str(upload)),
            ("reply-current", "--to", "spaces/both/messages/never-told", "--body", "x"),
            ("react", "--message", "spaces/both/messages/never-told", "--emoji", "x"),
        ):
            with self.subTest(verb=verb, args=args):
                result = self.run_command(verb, *args)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("any of these accounts: one, two. Nothing was sent; add --account NAME", result.stderr)
                self.assertEqual(self.requests, [])

    def test_other_commands_keep_meaning_the_first_account_and_say_so(self):
        self.two()
        for verb, *args in (("spaces",), ("owners",), ("state", "reset"), ("read", "--space", "spaces/both"),
                            ("join", "--space", "spaces/new"), ("join", "--check"), ("status", "--json")):
            with self.subTest(verb=verb):
                result = self.run_command(verb, *args)
                self.assertEqual(self.went_to(result), "gchat")
                self.assertIn("this is about the account one; for another add --account NAME (one, two)", result.stderr)
        self.assertEqual(self.went_to(self.run_command("read", "--space", "spaces/only-two")), "gchat-2")
        self.assertEqual(self.went_to(self.run_command("resolve", TOLD_BY_TWO, "--accept")), "gchat-2")

    def test_a_name_with_a_space_and_a_join_where_one_account_is_already(self):
        self.two()
        self.announce("gchat", "my bot", ["spaces/both", "spaces/only-one"])
        for service in ("gchat", "gchat-2"):
            self.responses[f"{self.prefix}/svc/{service}/status"] = (200, {"health": {"state": "ready"}})
        result = self.run_command("status")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.count("Health: ready"), 2)
        self.assertLess(result.stdout.index("(This was the account my bot.)"), result.stdout.index("(This was the account two.)"))
        self.requests.clear()
        result = self.run_command("join", "--space", "spaces/only-two")
        self.assertEqual(self.went_to(result), "gchat")
        self.assertIn("this is about the account my bot", result.stderr)

    def test_status_shows_both_the_first_one_first(self):
        self.two()
        for service, state in (("gchat", "ready"), ("gchat-2", "needs-sign-in")):
            self.responses[f"{self.prefix}/svc/{service}/status"] = (200, {"health": {"state": state}})
        result = self.run_command("status")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(result.stdout.startswith("Health: ready"), result.stdout)
        first, second = result.stdout.split("(This was the account one.)")
        self.assertIn("Health: needs-sign-in", second)
        self.assertIn("(This was the account two.)", second)
        self.responses[f"{self.prefix}/svc/gchat-2/status"] = (503, {"error": "down"})
        result = self.run_command("status")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Health: ready", result.stdout)

    def test_status_shows_which_account_waits_for_an_answer_of_gc(self):
        self.two()
        self.responses[f"{self.prefix}/svc/gchat/status"] = (200, {"health": {"state": "ready"}, "unanswered": 0})
        self.responses[f"{self.prefix}/svc/gchat-2/status"] = (200, {"health": {"state": "ready"}, "pending": 1, "unanswered": 1, "deliveries": [
            {"id": "waiting-id", "status": "intent", "cause": "unanswered", "unanswered_at": "2026-11-10T20:22:58Z", "created": "2026-11-10T20:20:58Z"}]})
        result = self.run_command("status")
        self.assertEqual(result.returncode, 0, result.stderr)
        first, second = result.stdout.split("(This was the account one.)")
        self.assertNotIn("unanswered", first)
        self.assertIn("unanswered: 1 of the pending", second)
        self.assertIn("a POST got no answer from gc at 2026-11-10T20:22:58Z", second)

    def test_a_second_service_that_does_not_run_takes_nothing_from_the_first(self):
        self.two()
        self.responses[f"{self.prefix}/svc/gchat/status"] = (200, {"health": {"state": "ready"}})
        for why, account, left in (("refused, with the first one's name", "one", {"idle": "stopped"}), ("refused", "two", {"idle": "stopped"}),
                                   ("it still waits for the first", "two", {"idle": "waiting"}), ("it crashed", "two", {"minutes": 10}),
                                   ("it crashed with the first one's name", "one", {"minutes": 10})):
            with self.subTest(why=why):
                self.announce("gchat-2", account, ["spaces/both", "spaces/only-two"], **left)
                self.requests.clear()
                result = self.run_command("status")
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(self.went_to(result), "gchat")
                self.assertTrue(result.stdout.startswith("Health: ready"), result.stdout)
                self.assertIn(f"The account {account} of the service gchat-2 does not run", result.stdout)
                for verb, *args in (("publish", "--conversation-id", "spaces/new", "--body", "x"), ("publish", "--conversation-id", "spaces/only-one", "--body", "x"),
                                    ("publish", "--account", "one", "--conversation-id", "spaces/both", "--body", "x"),
                                    ("reply-current", "--to", TOLD_BY_ONE, "--body", "x"), ("spaces", "--account", "one"), ("spaces",)):
                    with self.subTest(verb=verb, args=args):
                        self.assertEqual(self.went_to(self.run_command(verb, *args)), "gchat")
                # What it told or alone could see is not answered under the first one's name.
                for args in (("--to", TOLD_BY_TWO), ("--conversation-id", "spaces/only-two")):
                    with self.subTest(args=args):
                        self.assertEqual(self.went_to(self.run_command("publish", *args, "--body", "x")), "gchat-2")
                result = self.run_command("publish", "--conversation-id", "spaces/both", "--body", "x")
                self.assertIn("Nothing was sent; add --account NAME", result.stderr)
                self.assertEqual(self.requests, [])
                if account == "two":  # its sign-in is how it can come back
                    self.assertEqual(self.went_to(self.run_command("spaces", "--account", "two")), "gchat-2")

    def test_two_running_services_with_one_name_are_refused(self):
        self.two()
        self.announce("gchat-2", "one", ["spaces/both"])
        result = self.run_command("spaces", "--account", "one")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("two services use this account name", result.stderr)

    def test_an_account_flag_without_a_name_picks_nobody(self):
        self.two()
        for args in (("--add", "--account"), ("--account", "--add"), ("--account", "-h"), ("--account",)):
            with self.subTest(args=args):
                result = self.run_command("owners", *args)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("--account requires a value", result.stderr)
                self.assertEqual(self.requests, [])

    def test_where_the_account_comes_first_the_refusal_says_so(self):
        self.two()
        for verb, *args in (("status", "--json"), ("state", "reset"), ("stopwatch", "--json")):
            with self.subTest(verb=verb):
                result = self.run_command(verb, *args, "--account", "two")
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("--account NAME comes first", result.stderr)
                self.assertEqual(self.requests, [])

    def test_a_first_service_that_has_not_spoken_yet_can_still_be_meant(self):
        self.two()
        (self.shared / "gchat.json").unlink()
        result = self.run_command("publish", "--conversation-id", "spaces/only-two", "--body", "x")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.requests, [])
        self.assertEqual(self.went_to(self.run_command("spaces")), "gchat")

    def test_a_stray_file_in_the_folder_hides_no_account(self):
        self.two()
        (self.shared / "a.json").write_text('{"service":')
        (self.shared / "b.json").write_text("[]")
        result = self.run_command("publish", "--conversation-id", "spaces/both", "--body", "x")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("any of these accounts: one, two", result.stderr)
        self.assertEqual(self.went_to(self.run_command("publish", "--conversation-id", "spaces/only-two", "--body", "x")), "gchat-2")

    def test_a_message_id_cannot_lead_out_of_the_folder(self):
        self.two()
        (self.city / "secret").write_text("gchat-2")
        result = self.run_command("resolve", "spaces/both/messages/../../../../../secret", "--accept")
        self.assertEqual(self.went_to(result), "gchat")

    def test_a_city_with_one_account_is_as_before(self):
        plain = dict(self.env)
        for env in (plain, {k: v for k, v in plain.items() if k != "GC_CITY_PATH"}):
            self.env = env
            self.respond("/commands/publish", SENT)
            for verb, *args in (("publish", "--conversation-id", "spaces/x", "--body", "x"), ("spaces",),
                                ("reply-current", "--to", "spaces/x/messages/m", "--body", "x"), ("status",)):
                with self.subTest(verb=verb):
                    result = self.run_command(verb, *args)
                    self.assertEqual(self.went_to(result), "gchat")
                    self.assertNotIn("account", result.stderr)
        result = self.run_command("spaces", "--account", "two")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("leave --account out", result.stderr)


class SecretsTest(TwoAccountsFixture):
    """auth, stopwatch and the doctor read the chosen service's folder and no other."""

    def setUp(self):
        super().setUp()
        self.pack = self.root / "packs/gchat"
        shutil.copytree(PACK / "commands", self.pack / "commands")
        shutil.copytree(PACK / "doctor", self.pack / "doctor")
        shutil.copytree(SECOND, self.root / "packs/gchat-2")
        self.adapter = self.root / "adapter"
        self.adapter.write_text('#!/bin/sh\nprintf "%s\\n" "args=$*" "project=${GCHAT_PROJECT_ID:-}" '
                                '"secrets=${GC_SERVICE_SECRETS_DIR:-}" "env=${GC_GCHAT_ADAPTER_ENV:-}" "state=${GCHAT_STATE_FILE:-}"\n')
        self.adapter.chmod(0o755)
        self.env.update(GC_PACK_DIR=str(self.pack), GC_GCHAT_ADAPTER_BIN=str(self.adapter))
        for service in ("gchat", "gchat-2"):
            (self.secrets(service) / "env").write_text(
                f"GCHAT_PROJECT_ID=project-of-{service}\nGCHAT_PUBSUB_TOPIC=t\nGCHAT_PUBSUB_SUBSCRIPTION=s\nGCHAT_OAUTH_CLIENT_FILE=c\n"
                f"GC_CITY_NAME=examplecity\nGC_API_BASE_URL={self.env['GC_API_BASE_URL']}\n")

    def secrets(self, service):
        return self.city / ".gc/services" / service / "secrets"

    def run_script(self, path, *args):
        return subprocess.run(["sh", str(path), *args], env=self.env, text=True, capture_output=True, timeout=10)

    def test_auth_signs_in_the_account_it_names(self):
        self.two()
        auth = self.pack / "commands/auth.sh"
        inherited = {"GC_SERVICE_SECRETS_DIR": str(self.secrets("gchat")), "GC_GCHAT_ADAPTER_ENV": str(self.secrets("gchat") / "env"),
                     "GCHAT_STATE_FILE": str(self.secrets("gchat").parent / "state.json")}
        theirs = {key: value.replace("/services/gchat/", "/services/gchat-2/") for key, value in inherited.items()}
        for extra in ({}, inherited, theirs, {"GC_GCHAT_ADAPTER_ENV": theirs["GC_GCHAT_ADAPTER_ENV"]}, {"GCHAT_STATE_FILE": theirs["GCHAT_STATE_FILE"]}):
            for account, service in (("one", "gchat"), ("two", "gchat-2")):
                with self.subTest(account=account, inherited=extra):
                    saved, self.env = self.env, self.env | extra
                    result = self.run_script(auth, "--account", account, "--check")
                    self.env = saved
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertIn(f"project=project-of-{service}\n", result.stdout)
                    self.assertIn(f"secrets={self.secrets(service)}\n", result.stdout)
                    self.assertIn("args=auth --check\n", result.stdout)
                    if account == "two" or extra != inherited:  # nothing of the other account's
                        self.assertIn("env=\nstate=\n", result.stdout)
        result = self.run_script(auth)  # the 16-hour sign-in of the first account stays the same command
        self.assertIn("project=project-of-gchat\n", result.stdout)
        self.assertIn("this is about the account one", result.stderr)
        # Without a name, a secrets file in the environment says whose sign-in it is.
        self.env = self.env | theirs
        self.assertIn("project=project-of-gchat-2\n", self.run_script(auth).stdout)
        result = self.run_script(auth, "--check", "--account", "one")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("--account NAME comes first", result.stderr)

    def test_auth_reaches_an_account_that_was_refused(self):
        self.two()
        self.announce("gchat-2", "two", [], idle="stopped")
        result = self.run_script(self.pack / "commands/auth.sh", "--account", "two")
        self.assertIn("project=project-of-gchat-2\n", result.stdout, result.stderr)

    def test_in_a_city_with_one_account_the_shell_says_whose_files(self):
        # auth asks whose the paths are only when no secrets file is named.
        state = str(self.secrets("gchat-2").parent / "state.json")
        self.env["GCHAT_STATE_FILE"] = state
        result = self.run_script(self.pack / "commands/auth.sh", "--check")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f"state={state}\n", result.stdout)
        # The doctor keeps what the adapter prints to itself, so the adapter writes it down.
        self.env["GC_GCHAT_ADAPTER_ENV"] = str(self.secrets("gchat-2") / "env")
        self.adapter.write_text(self.adapter.read_text() + 'printf "%s" "$GCHAT_PROJECT_ID" > "$0.read"\n')
        self.run_script(self.pack / "doctor/gchat/run.sh")
        self.assertEqual(Path(f"{self.adapter}.read").read_text(), "project-of-gchat-2")

    def test_the_second_service_ignores_paths_the_supervisor_inherited(self):
        run = self.pack / "adapter/run.sh"
        run.parent.mkdir()
        shutil.copyfile(PACK / "adapter/run.sh", run)
        inherited = {"GC_GCHAT_ADAPTER_ENV": str(self.secrets("gchat") / "env"),
                     "GCHAT_STATE_FILE": str(self.secrets("gchat").parent / "state.json")}
        for service, project, state in (("gchat-2", "project-of-gchat-2", ""), ("gchat", "project-of-gchat", inherited["GCHAT_STATE_FILE"])):
            with self.subTest(service=service):
                env = self.env | inherited | {"GC_SERVICE_NAME": service, "GC_SERVICE_SECRETS_DIR": str(self.secrets(service))}
                result = subprocess.run(["bash", str(run)], env=env, text=True, capture_output=True, timeout=10)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn(f"project={project}\n", result.stdout)
                self.assertIn(f"state={state}\n", result.stdout)

    def test_stopwatch_reads_the_account_it_names(self):
        self.two()
        shutil.copyfile(PACK / "pack.toml", self.pack / "pack.toml")
        services = {"one": self.city / ".gc/services/gchat", "two": self.city / ".gc/services/gchat-2"}
        for account, folder in services.items():
            (folder / "stopwatch-2026-12.jsonl").write_text(json.dumps(
                {"event": "inbound", "channel": "gchat", "conversation": f"spaces/of-{account}", "message": "m", "release": f"of-{account}", "at": "2026-12-01T10:00:01Z",
                 "message_at": "2026-12-01T10:00:00Z"}) + "\n")
        for inherited in (None, *services.values()):
            for account in services:
                with self.subTest(account=account, inherited=inherited):
                    env = self.env | ({"GC_SERVICE_STATE_ROOT": str(inherited)} if inherited else {})
                    result = subprocess.run(["sh", str(self.pack / "commands/stopwatch.sh"), "--account", account, "--json"],
                                            env=env, text=True, capture_output=True, timeout=10)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertIn(f"of-{account}", result.stdout)
                    self.assertEqual(result.stdout.count("of-"), 1, result.stdout)

    def test_each_doctor_checks_its_own_service(self):
        self.two()
        gc = self.root / "gc"
        gc.write_text('#!/bin/sh\nprintf "%s" \'{"config":{"ExtMsg":{"DefaultRoutes":[{"Provider":"gchat","Agent":"mayor"}]}}}\'\n')
        gc.chmod(0o755)
        self.env["GC_BIN"] = str(gc)
        for service, pack in (("gchat", "gchat"), ("gchat-2", "gchat-2")):
            with self.subTest(service=service):
                self.responses[f"{self.prefix}/svc/{service}/status"] = (200, {"subscription": {"state": "ACTIVE"}})
                self.env["GC_PACK_DIR"] = str(self.root / "packs" / pack)
                result = self.run_script(self.root / "packs" / pack / "doctor" / pack / "run.sh")
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(self.went_to(result), service)
                self.assertTrue(result.stdout.startswith(service + ": secrets valid"), result.stdout)
        # The first one's check stays its own: beside a refused service with its name, and with the other's files in the shell.
        self.announce("gchat-2", "one", [], idle="stopped")
        self.env["GC_PACK_DIR"] = str(self.root / "packs/gchat")
        saved, self.env = self.env, self.env | {"GC_GCHAT_ADAPTER_ENV": str(self.secrets("gchat-2") / "env")}
        script = self.adapter.read_text()
        self.adapter.write_text(script + 'test "$GCHAT_PROJECT_ID" = project-of-gchat\n')
        result = self.run_script(self.root / "packs/gchat/doctor/gchat/run.sh")
        self.adapter.write_text(script)
        self.env = saved
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.went_to(result), "gchat")
        # Nor does the refused one's check ask the first one, whose name it has.
        self.requests.clear()
        for left in ({"idle": "stopped"}, {"idle": "waiting"}, {"minutes": 10}):
            with self.subTest(left=left):
                self.announce("gchat-2", "one", [], **left)
                self.env["GC_PACK_DIR"] = str(self.root / "packs/gchat-2")
                result = self.run_script(self.root / "packs/gchat-2/doctor/gchat-2/run.sh")
                self.assertEqual(result.returncode, 2, result.stdout)
                self.assertIn("the service gchat-2 does not run", result.stderr)
                self.assertEqual(self.requests, [])
        # Both run with one name for a moment: each check asks its own service.
        self.announce("gchat-2", "one", [])
        for pack in ("gchat", "gchat-2"):
            self.env["GC_PACK_DIR"] = str(self.root / "packs" / pack)
            self.assertEqual(self.went_to(self.run_script(self.root / "packs" / pack / "doctor" / pack / "run.sh")), pack)
        self.announce("gchat-2", "two", ["spaces/both", "spaces/only-two"])
        # A route for the first account alone is none for the second.
        gc.write_text(gc.read_text().replace('"Provider":"gchat"', '"Provider":"gchat","AccountID":"one"'))
        self.env["GC_PACK_DIR"] = str(self.root / "packs/gchat")
        self.assertEqual(self.run_script(self.root / "packs/gchat/doctor/gchat/run.sh").returncode, 0)
        self.env["GC_PACK_DIR"] = str(self.root / "packs/gchat-2")
        result = self.run_script(self.root / "packs/gchat-2/doctor/gchat-2/run.sh")
        self.assertEqual(result.returncode, 2)
        self.assertIn("this account, if the route names one", result.stderr)
        # Nor does the first one's name have to be known yet, just after its start.
        saved = (self.shared / "gchat.json").read_text()
        (self.shared / "gchat.json").unlink()
        self.env["GC_PACK_DIR"] = str(self.root / "packs/gchat")
        result = self.run_script(self.root / "packs/gchat/doctor/gchat/run.sh")
        self.assertEqual(result.returncode, 0, result.stderr)
        (self.shared / "gchat.json").write_text(saved)
        self.env["GC_PACK_DIR"] = str(self.root / "packs/gchat-2")
        # A second service that never started is not reported by the first one's state.
        (self.shared / "gchat-2.json").unlink()
        self.requests.clear()
        result = self.run_script(self.root / "packs/gchat-2/doctor/gchat-2/run.sh")
        self.assertEqual(result.returncode, 2)
        self.assertIn("the service gchat-2 has not started", result.stderr)
        self.assertEqual(self.requests, [])
        shutil.rmtree(self.root / "packs/gchat")
        result = self.run_script(self.root / "packs/gchat-2/doctor/gchat-2/run.sh")
        self.assertEqual(result.returncode, 2)
        self.assertIn("import both from the same commit", result.stderr)


class SecondPackTest(unittest.TestCase):
    def test_it_adds_one_service_that_runs_the_first_packs_adapter(self):
        with (SECOND / "pack.toml").open("rb") as stream:
            pack = tomllib.load(stream)
        with (PACK / "pack.toml").open("rb") as stream:
            first = tomllib.load(stream)
        [service], [first_service] = pack["service"], first["service"]
        self.assertEqual(service["name"], "gchat-2")
        self.assertEqual((SECOND / service["process"]["command"][0]).resolve(), (PACK / "adapter/run.sh").resolve())
        self.assertTrue(os.access(SECOND / service["process"]["command"][0], os.X_OK))
        for key in ("kind", "publication"):
            self.assertEqual(service[key], first_service[key])
        self.assertEqual(service["process"]["health_path"], first_service["process"]["health_path"])

    def test_the_first_pack_does_not_know_of_it(self):
        self.assertNotIn("gchat-2", (PACK / "pack.toml").read_text())
        self.assertFalse((SECOND / "commands").exists())


if __name__ == "__main__":
    unittest.main()
