"""Exercise the teams pack's shell entry points without Microsoft or a running city."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import threading
import tomllib
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlsplit


PACK = Path(__file__).resolve().parents[1]


def isolated_path(root):
    """A PATH with the shell tools the scripts use and no Go or installed adapter."""
    tools = root / "tools"
    tools.mkdir()
    for name in ("sh", "bash", "dirname", "basename", "find", "sed", "printenv", "curl", "jq", "cat"):
        found = shutil.which(name)
        if found:
            (tools / name).symlink_to(found)
    return tools


def stub(path, marker):
    """An adapter stand-in that prints its marker, its arguments and the key holder socket."""
    path.write_text('#!/bin/sh\nif [ "${1:-}" = version ]; then echo 0.1.0; exit 0; fi\n'
                    f'printf "%s\\n" "{marker}" "$@" "socket=${{TEAMS_KEYHOLDER_SOCKET:-}}" '
                    '"env=${GC_TEAMS_ADAPTER_ENV:-}" "secrets=${GC_SERVICE_SECRETS_DIR:-}" '
                    '"state=${TEAMS_STATE_FILE:-}" "agent=${TEAMS_AGENT:-}"\n')
    path.chmod(0o755)


class PackManifestTest(unittest.TestCase):
    def test_one_private_proxy_process_service_shaped_on_gchat(self):
        manifest = tomllib.loads((PACK / "pack.toml").read_text())
        self.assertEqual(manifest["pack"], {"name": "teams", "version": manifest["pack"]["version"], "schema": 2})
        self.assertEqual(manifest["service"], [{
            "name": "teams", "kind": "proxy_process",
            "publication": {"visibility": "private"},
            "process": {"command": ["./adapter/run.sh"], "health_path": "/healthz"},
        }])
        self.assertRegex(manifest["pack"]["version"], r"^\d+\.\d+\.\d+$")


class RunShTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.pack = self.root / "pack"
        (self.pack / "adapter").mkdir(parents=True)
        shutil.copy(PACK / "adapter/run.sh", self.pack / "adapter")
        shutil.copy(PACK / "adapter/build.sh", self.pack / "adapter")
        shutil.copytree(PACK / "commands", self.pack / "commands")
        shutil.copy(PACK / "pack.toml", self.pack)
        self.bin = isolated_path(self.root)
        self.env_file = self.root / "env"
        self.env = {"PATH": str(self.bin), "HOME": str(self.root), "GC_TEAMS_ADAPTER_ENV": str(self.env_file)}

    def run_adapter(self):
        return subprocess.run([str(self.pack / "adapter/run.sh")], cwd=self.root,
                              env=self.env, text=True, capture_output=True, timeout=20)

    def test_a_missing_secrets_file_names_the_file_and_the_required_key(self):
        stub(self.bin / "gc-teams-adapter", "PATH")
        result = self.run_adapter()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(f"Missing secrets file: {self.env_file}; required keys: TEAMS_KEYHOLDER_SOCKET", result.stderr)
        self.assertEqual(result.stdout, "")

    def test_a_file_without_the_socket_names_the_missing_key(self):
        stub(self.bin / "gc-teams-adapter", "PATH")
        self.env_file.write_text("TEAMS_AGENT=mayor\n")
        # An exported socket does not count: the key belongs to the secrets file.
        self.env["TEAMS_KEYHOLDER_SOCKET"] = "/exported/elsewhere.sock"
        result = self.run_adapter()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(f"secrets {self.env_file}: missing required key TEAMS_KEYHOLDER_SOCKET", result.stderr)
        self.assertEqual(result.stdout, "")

    def test_a_binary_on_path_runs_before_any_build(self):
        stub(self.bin / "gc-teams-adapter", "PATH")
        stub(self.pack / "adapter/gc-teams-adapter", "LOCAL")
        self.env_file.write_text("TEAMS_KEYHOLDER_SOCKET=/run/example/keyholder.sock\n")
        result = self.run_adapter()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(result.stdout.startswith("PATH\nserve\nsocket=/run/example/keyholder.sock\n"), result.stdout)
        self.assertIn(f"using {self.bin}/gc-teams-adapter (version 0.1.0)", result.stderr)

    def test_the_override_runs_first_and_process_settings_survive_the_file(self):
        stub(self.bin / "gc-teams-adapter", "PATH")
        stub(self.root / "chosen binary", "OVERRIDE")
        self.env["GC_TEAMS_ADAPTER_BIN"] = "chosen binary"
        self.env_file.write_text("TEAMS_KEYHOLDER_SOCKET=/run/example/keyholder.sock\nTEAMS_STATE_FILE=/from-file/state.json\n")
        self.env["TEAMS_STATE_FILE"] = str(self.root / "process 'quoted' $(touch SHOULD_NOT_EXIST).json")
        result = self.run_adapter()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(result.stdout.startswith("OVERRIDE\nserve\n"), result.stdout)
        self.assertIn(f"state={self.env['TEAMS_STATE_FILE']}\n", result.stdout)
        self.assertFalse((self.root / "SHOULD_NOT_EXIST").exists())

    def test_without_a_binary_or_go_the_build_says_so(self):
        self.env_file.write_text("TEAMS_KEYHOLDER_SOCKET=/run/example/keyholder.sock\n")
        result = self.run_adapter()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("no Go toolchain found on PATH; install gc-teams-adapter on PATH", result.stderr)


class AuthCommandTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.pack = self.root / "pack"
        (self.pack / "adapter").mkdir(parents=True)
        shutil.copytree(PACK / "commands", self.pack / "commands")
        stub(self.pack / "adapter/gc-teams-adapter", "LOCAL")
        self.env = {"PATH": str(isolated_path(self.root)), "HOME": str(self.root), "GC_PACK_DIR": str(self.pack)}

    def run_auth(self, *args):
        return subprocess.run(["sh", str(self.pack / "commands/auth.sh"), *args],
                              env=self.env, text=True, capture_output=True, timeout=10)

    def test_check_is_forwarded_with_the_secrets_loaded(self):
        env = self.root / "custom secrets/env"
        env.parent.mkdir()
        env.write_text("TEAMS_KEYHOLDER_SOCKET=/run/example/keyholder.sock\nTEAMS_AGENT=ops\n")
        self.env["GC_TEAMS_ADAPTER_ENV"] = str(env)
        self.env["GC_TEAMS_ADAPTER_BIN"] = str(self.pack / "adapter/gc-teams-adapter")
        result = self.run_auth("--check")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(result.stdout.startswith("LOCAL\nauth\n--check\nsocket=/run/example/keyholder.sock\n"), result.stdout)
        self.assertIn(f"env={env}\n", result.stdout)
        self.assertIn("agent=ops\n", result.stdout)

    def test_the_city_context_resolves_the_service_secrets(self):
        secrets = self.root / "examplecity/.gc/services/teams/secrets"
        secrets.mkdir(parents=True)
        (secrets / "env").write_text("TEAMS_KEYHOLDER_SOCKET=/run/example/keyholder.sock\n")
        self.env["GC_CITY_PATH"] = str(self.root / "examplecity")
        self.env["GC_TEAMS_ADAPTER_BIN"] = str(self.pack / "adapter/gc-teams-adapter")
        result = self.run_auth("--check")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f"secrets={secrets}\n", result.stdout)

    def test_enroll_uses_the_service_launcher(self):
        env = self.root / "env"
        env.write_text("TEAMS_KEYHOLDER_SOCKET=/run/example/keyholder.sock\n")
        self.env["GC_TEAMS_ADAPTER_ENV"] = str(env)
        self.env["GC_TEAMS_ADAPTER_BIN"] = str(self.pack / "adapter/gc-teams-adapter")
        result = subprocess.run(["sh", str(self.pack / "commands/enroll.sh"), "--name", "test box"],
                                env=self.env, text=True, capture_output=True, timeout=10)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(result.stdout.startswith("LOCAL\nenroll\n--name\ntest box\n"))

    def test_missing_secrets_name_the_file_and_key(self):
        self.env["GC_TEAMS_ADAPTER_ENV"] = str(self.root / "missing")
        result = self.run_auth("--check")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Missing secrets file:", result.stderr)
        self.assertIn("TEAMS_KEYHOLDER_SOCKET", result.stderr)


class ProxyFixture(unittest.TestCase):
    """A stand-in for gc's API that serves the teams service's routes."""

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.responses = {}
        self.requests = []
        owner = self

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                path = urlsplit(self.path).path
                owner.requests.append(path)
                status, response = owner.responses.get(path, (404, {"error": "unexpected route"}))
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(json.dumps(response).encode())

            def do_POST(self):
                self.rfile.read(int(self.headers.get("Content-Length", 0)))
                self.do_GET()

            def log_message(self, *args):
                pass

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)
        self.env = {"PATH": os.environ["PATH"], "HOME": str(self.root),
                    "GC_PACK_DIR": str(PACK), "GC_CITY_NAME": "examplecity",
                    "GC_API_BASE_URL": f"http://127.0.0.1:{self.server.server_port}"}
        self.service = "/v0/city/examplecity/svc/teams"

    def respond(self, route, value, status=200):
        self.responses[self.service + route] = (status, value)


SEND_USAGE = {
    "reply-current": "Usage: gc teams reply-current (--conversation-id <chatId> | --to <item>) "
                     "(--body TEXT | --body-file PATH) [--idempotency-key KEY]",
    "publish": "Usage: gc teams publish --conversation-id <chatId> (--body TEXT | --body-file PATH) [--idempotency-key KEY]",
}

CHAT_USAGE = {
    "members": "Usage: gc teams members --conversation-id <chatId>",
    "start-chat": "Usage: gc teams start-chat (--member <sign-in name> | --outsider <user id>/<company id>)... "
                  "[--name TEXT] [--group] [--idempotency-key KEY]",
    "add-member": "Usage: gc teams add-member --conversation-id <chatId> "
                  "(--member <sign-in name> | --outsider <user id>/<company id>) [--idempotency-key KEY]",
}


class ChatCommandTest(ProxyFixture):
    def run_verb(self, verb, *args):
        return subprocess.run(["sh", str(PACK / "commands" / f"{verb}.sh"), *args],
                              env=self.env, text=True, capture_output=True, timeout=10)

    def test_bad_arguments_print_usage_without_calling_the_proxy(self):
        chat = ["--conversation-id", "19:chat@thread.v2"]
        alex, sam = ["--member", "alex@example.com"], ["--member", "sam@example.com"]
        for verb, args in (
            ("members", []),
            ("members", [*chat, "extra"]),
            ("members", [*chat, *alex]),
            ("members", ["--conversation-id", "../me"]),
            ("members", ["--conversation-id"]),
            ("start-chat", []),
            ("start-chat", ["--name", "Plans"]),
            ("start-chat", ["--name", "Plans", *alex]),
            ("start-chat", [*chat, *alex]),
            ("start-chat", [*alex, "--member", ""]),
            ("start-chat", [*alex, "--group", "yes"]),
            ("start-chat", [*alex, "--name", "a", "--name", "b", *sam]),
            ("add-member", chat),
            ("add-member", alex),
            ("add-member", [*chat, *alex, *sam]),
            ("add-member", [*chat, *alex, "--group"]),
            ("add-member", ["--conversation-id", "bad chat", *alex]),
        ):
            with self.subTest(verb=verb, args=args):
                result = self.run_verb(verb, *args)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(CHAT_USAGE[verb], result.stderr)
                self.assertEqual(result.stdout, "")
        self.assertEqual(self.requests, [])

    def test_help_prints_usage(self):
        for verb, usage in CHAT_USAGE.items():
            result = self.run_verb(verb, "--help")
            self.assertEqual((result.returncode, result.stdout), (0, usage + "\n"))

    def test_an_adapter_older_than_the_pack_is_named(self):
        # An adapter without these verbs answers Go's plain 404.
        for verb, args in (("members", ["--conversation-id", "19:chat@thread.v2"]),
                           ("start-chat", ["--member", "alex@example.com"])):
            result = self.run_verb(verb, *args)
            self.assertEqual(result.returncode, 1)
            self.assertIn("HTTP 404", result.stderr)
            self.assertIn("older than this pack", result.stderr)

    def test_an_answer_without_an_outcome_says_so(self):
        for answer in ({}, {"done": True}, "not an answer of the adapter"):
            self.respond("/commands/add-member", answer)
            result = self.run_verb("add-member", "--conversation-id", "19:chat@thread.v2", "--member", "alex@example.com")
            self.assertEqual((result.returncode, result.stdout), (1, ""))
            self.assertIn("run the same command again with the same key", result.stderr)

    def test_a_start_the_service_never_answered_is_unknown_and_names_its_key(self):
        self.respond("/commands/start-chat", {"error": "bad gateway"}, 502)
        result = self.run_verb("start-chat", "--member", "alex@example.com", "--idempotency-key", "example-key")
        self.assertEqual(result.returncode, 1)
        for words in ("HTTP 502", "outcome is unknown", "--idempotency-key example-key"):
            self.assertIn(words, result.stderr)


class ResubscribeCommandTest(ProxyFixture):
    ROUTE = "/commands/resubscribe"

    def run_it(self, *args):
        return subprocess.run(["sh", str(PACK / "commands/resubscribe.sh"), *args],
                              env=self.env, text=True, capture_output=True, timeout=10)

    def test_only_the_bare_command_asks_the_service(self):
        for args in (["now"], ["--force"], [""], ["--help", "now"]):
            result = self.run_it(*args)
            self.assertEqual((result.returncode, result.stdout, result.stderr), (2, "", "Usage: gc teams resubscribe\n"))
        result = self.run_it("--help")
        self.assertEqual((result.returncode, result.stdout), (0, "Usage: gc teams resubscribe\n"))
        self.assertEqual(self.requests, [])

    def test_it_prints_what_was_done(self):
        old = "Ended: the box's old subscription with Microsoft\n"
        for answer, code, out, err in (
            ({"ended": True, "done": True, "expires": "2030-01-02T03:04:05Z"}, 0,
             old + "Made new: a subscription until 2030-01-02T03:04:05Z\n", ""),
            ({"ended": True, "done": False, "reason": "there is no new one yet"}, 1, old, "gc teams: there is no new one yet\n"),
            ({"ended": False, "done": False, "reason": "nothing was changed"}, 1, "", "gc teams: nothing was changed\n"),
        ):
            self.respond(self.ROUTE, answer)
            result = self.run_it()
            self.assertEqual((result.returncode, result.stdout, result.stderr), (code, out, err))

    def test_an_answer_without_an_outcome_says_so(self):
        for answer in ({}, [], "not an answer of the adapter"):
            self.respond(self.ROUTE, answer)
            result = self.run_it()
            self.assertEqual((result.returncode, result.stdout), (1, ""))
            self.assertIn("named no outcome", result.stderr)

    def test_an_older_adapter_and_a_lost_answer_are_told_apart(self):
        result = self.run_it()
        self.assertEqual((result.returncode, result.stdout), (1, ""))
        self.assertIn("older than this pack", result.stderr)
        self.assertNotIn("unknown", result.stderr)
        self.respond(self.ROUTE, {"error": "bad gateway"}, 502)
        result = self.run_it()
        self.assertEqual((result.returncode, result.stdout), (1, ""))
        self.assertIn("HTTP 502", result.stderr)
        self.assertIn("outcome is unknown", result.stderr)


class SendCommandTest(ProxyFixture):
    def test_bad_arguments_print_usage_without_calling_the_proxy(self):
        item = "teams:19:chat@thread.v2/123"
        chat = ["--conversation-id", "19:chat@thread.v2"]
        for verb, args in (
            ("reply-current", ["--to", item]),
            ("reply-current", chat),
            ("reply-current", ["--body", "text"]),
            ("reply-current", ["--to", item, *chat, "--body", "text"]),
            ("reply-current", [*chat, "--to", item, "--body", "text"]),
            ("reply-current", [*chat, *chat, "--body", "text"]),
            ("reply-current", ["--to", item, "--to", item, "--body", "text"]),
            *((verb, ["--conversation-id", bad, "--body", "text"]) for verb in SEND_USAGE for bad in
              ("..", "../me", "bad chat", "chat/1", "chat?x", "chat\n", item)),
            ("reply-current", ["--to", item, "--body", "text", "--body-file", "file"]),
            ("publish", ["--conversation-id", "chat", "--body", ""]),
            ("publish", ["--to", item, "--body", "text"]),
            ("publish", ["--conversation-id", "chat", "--body-file", "missing"]),
            ("reply-current", ["--body", "text", "--to"]),
            *(("reply-current", ["--to", bad, "--body", "text"]) for bad in
              ("chat/123", "teams:chat", "teams:/123", "teams:chat/", "teams:chat/1/2",
               "teams:chat/1\n", "teams:bad chat/1", "teams:../123", "teams:chat/1?x")),
        ):
            with self.subTest(verb=verb, args=args):
                result = subprocess.run(["sh", str(PACK / "commands" / f"{verb}.sh"), *args],
                                        env=self.env, text=True, capture_output=True, timeout=5)
                self.assertEqual((result.returncode, result.stdout, result.stderr), (2, "", SEND_USAGE[verb] + "\n"))
        self.assertEqual(self.requests, [])


class StatusCommandTest(ProxyFixture):
    def run_status(self, *args):
        return subprocess.run(["sh", str(PACK / "commands/status.sh"), *args],
                              env=self.env, text=True, capture_output=True, timeout=10)

    def test_inbound_status(self):
        self.respond("/status", {"state": "ready", "inbound": {"enabled": False}})
        self.assertIn("Inbound: off", self.run_status().stdout)
        self.respond("/status", {"state": "ready", "inbound": {"enabled": True, "enrolled": True,
                                 "held": 2, "dropped": 3, "rejected": 1, "expires": "soon",
                                 "last_notice": "earlier", "last_ack": "later"}})
        output = self.run_status().stdout
        for detail in ("enrolled", "held 2", "dropped 3", "soon", "earlier", "later",
                       # An adapter older than this pack does not send the first three.
                       "Reader: 0 waiting at gc, 0 chats behind a draft, 0 unconfirmed, 1 dropped."):
            self.assertIn(detail, output)

    def test_a_box_that_does_not_hear(self):
        reason = "Microsoft has not confirmed the subscription since 2030-01-02T03:04:05Z; messages may not arrive"
        inbound = {"enabled": True, "enrolled": True, "retrying": True, "expires": "2030-01-03T02:04:05Z",
                   "last_confirmed": "2030-01-02T03:04:05Z", "renewal_failed_at": "2030-01-02T04:00:00Z",
                   "renewal_failure": "HTTP 503", "not_hearing": reason}
        self.respond("/status", {"state": "not-hearing", "reason": reason, "inbound": inbound})
        output = self.run_status().stdout
        self.assertTrue(output.startswith(f"State: not-hearing — {reason}\n"), output)
        self.assertIn("Inbound: enrolled, retrying, subscription expires 2030-01-03T02:04:05Z\n"
                      "Confirmed with Microsoft: 2030-01-02T03:04:05Z, "
                      "last failed renewal: 2030-01-02T04:00:00Z (HTTP 503)\n", output)
        self.respond("/status", {"state": "ready", "inbound": {"enabled": True, "enrolled": True}})
        self.assertIn("Confirmed with Microsoft: none, last failed renewal: none\n", self.run_status().stdout)

    def test_inbound_status_tells_waiting_from_dropped(self):
        self.respond("/status", {"state": "ready", "inbound": {"enabled": True, "enrolled": True, "held": 2,
                                 "dropped": 3, "waiting": 4, "kept": 5, "unconfirmed": 6, "rejected": 7}})
        output = self.run_status().stdout
        self.assertIn("Ingress: held 2, dropped 3.\n", output)
        self.assertIn("Reader: 4 waiting at gc, 5 chats behind a draft, 6 unconfirmed, 7 dropped.\n", output)

    def test_needs_sign_in_shows_the_app_and_the_lapse(self):
        self.respond("/status", {"state": "needs-sign-in", "reason": "the key holder refused the sign-in (sign_in_lapsed)",
                                 "since": "2030-01-02T03:04:05Z", "refusal": "sign_in_lapsed",
                                 "client_id": "example-client", "tenant": "example-tenant",
                                 "lapsed_at": "2030-01-02T03:00:00Z", "lapsed_error": "invalid_grant"})
        result = self.run_status()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout,
                         "State: needs-sign-in — the key holder refused the sign-in (sign_in_lapsed)\n"
                         "Since: 2030-01-02T03:04:05Z\n"
                         "Signed in as: nobody yet\n"
                         "Client id: example-client\n"
                         "Tenant: example-tenant\n"
                         "Lapsed: 2030-01-02T03:00:00Z (invalid_grant)\n")

    def test_ready_shows_the_account_and_says_what_the_key_holder_did_not_report(self):
        self.respond("/status", {"state": "ready", "reason": "the key holder serves Graph tokens",
                                 "since": "2030-01-02T03:04:05Z", "subject": "agent@example.com",
                                 "token_expires_at": "2030-01-02T04:04:05Z"})
        result = self.run_status()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout,
                         "State: ready — the key holder serves Graph tokens\n"
                         "Since: 2030-01-02T03:04:05Z\n"
                         "Signed in as: agent@example.com\n"
                         "Client id: not reported by the key holder\n"
                         "Tenant: not reported by the key holder\n"
                         "Token expires: 2030-01-02T04:04:05Z\n")

    def test_outbound_counts_and_last_error(self):
        self.respond("/status", {"state": "ready", "outbound": {
            "sent": 4, "queued": 2, "last_error": "Graph HTTP 403"}})
        result = self.run_status()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("Outbound: 4 sent, 2 queued", result.stdout)
        self.assertIn("Last send error: Graph HTTP 403", result.stdout)

    def test_json_prints_the_answer_as_it_is(self):
        value = {"state": "initializing", "reason": "no key holder socket at /run/x.sock (TEAMS_KEYHOLDER_SOCKET): it does not exist"}
        self.respond("/status", value)
        result = self.run_status("--json")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout), value)

    def test_an_http_error_and_bad_flags_fail(self):
        self.respond("/status", {"error": "service teams is not running"}, 503)
        result = self.run_status()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("HTTP 503", result.stderr)
        for args in (("--verbose",), ("--json", "extra")):
            result = self.run_status(*args)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("usage: status [--json]", result.stderr)
        self.assertEqual(self.requests, [self.service + "/status"])


class DoctorTest(ProxyFixture):
    def setUp(self):
        super().setUp()
        self.pack = self.root / "pack"
        (self.pack / "adapter").mkdir(parents=True)
        shutil.copytree(PACK / "commands", self.pack / "commands")
        shutil.copytree(PACK / "doctor", self.pack / "doctor")
        self.adapter = self.pack / "adapter/gc-teams-adapter"
        self.env_file = self.root / "env"
        self.env.update(GC_PACK_DIR=str(self.pack), GC_TEAMS_ADAPTER_ENV=str(self.env_file),
                        GC_TEAMS_ADAPTER_BIN=str(self.adapter))

    def adapter_says(self, output, code):
        self.adapter.write_text(f"#!/bin/sh\nprintf '%s\\n' '{output}'\nexit {code}\n")
        self.adapter.chmod(0o755)

    def run_doctor(self):
        return subprocess.run(["sh", str(self.pack / "doctor/teams/run.sh")],
                              env=self.env, text=True, capture_output=True, timeout=10)

    def test_a_missing_key_fails_the_check(self):
        self.env_file.write_text("TEAMS_AGENT=mayor\n")
        self.adapter_says("ready", 0)
        result = self.run_doctor()
        self.assertEqual(result.returncode, 2)
        self.assertIn("missing required key TEAMS_KEYHOLDER_SOCKET", result.stderr)

    def test_a_refused_sign_in_fails_with_the_adapters_words(self):
        self.env_file.write_text("TEAMS_KEYHOLDER_SOCKET=/run/example/keyholder.sock\n")
        self.adapter_says("needs-sign-in: the key holder refused with not_signed_in: no account is signed in", 1)
        result = self.run_doctor()
        self.assertEqual(result.returncode, 2)
        self.assertIn("sign-in check failed: needs-sign-in: the key holder refused with not_signed_in", result.stderr)
        self.assertEqual(self.requests, [])

    def test_a_service_not_ready_fails_and_ready_passes(self):
        self.env_file.write_text("TEAMS_KEYHOLDER_SOCKET=/run/example/keyholder.sock\n")
        self.adapter_says("ready", 0)
        self.respond("/status", {"state": "initializing", "reason": "asking"})
        result = self.run_doctor()
        self.assertEqual(result.returncode, 2)
        self.assertIn("the service is initializing; expected ready: asking", result.stderr)
        for reason in (
            "Microsoft has not confirmed the subscription since 2030-01-02T03:04:05Z; messages may not arrive",
            "The subscription with Microsoft has ended and there is no new one yet; messages may not arrive",
            "The box's clock was set back, so the age of Microsoft's last confirmation is not known; messages may not arrive",
            'Microsoft knows no company by the domain "company.example" that the key holder is set to, so no message from Teams is read; '
            "set the key holder to the company's id or to one of its domains, and restart the service",
            "The state file /example/inbound.json belongs to another account or app than the one that is signed in now, so no message from Teams is read. "
            "If the sign-in is right, move that file away and restart the service; what people wrote before that restart does not come in",
            '2 Teams notices did not name the company that this box is set to ("company not ours") and were dropped, the newest at 2030-01-02T03:04:05Z, so messages may not arrive. '
            "Check that company at the key holder (after a change restart the service), and if it is right, tell whoever runs the box. The next message that gets through clears this",
            '3 Teams notices came without Microsoft\'s proof token ("token missing") and were dropped, the newest at 2030-01-02T03:04:05Z, so messages may not arrive. '
            "Microsoft names one cause: the company's administrator has limited the app to certain accounts. Tell whoever runs the box: the pack's README has the step, "
            'under "Notices without a proof token". The next message that gets through clears this',
        ):
            with self.subTest(reason=reason):
                self.respond("/status", {"state": "not-hearing", "reason": reason})
                result = self.run_doctor()
                self.assertEqual(result.returncode, 2)
                self.assertIn(f"the service is not-hearing; expected ready: {reason}", result.stderr)
        self.respond("/status", {"state": "ready"})
        result = self.run_doctor()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "teams: secrets valid, key holder token accepted by Graph, service ready\n")

    def test_the_doctor_row_is_declared(self):
        row = tomllib.loads((PACK / "doctor/teams/doctor.toml").read_text())
        self.assertEqual(row["run"], "./run.sh")
        self.assertTrue(os.access(PACK / "doctor/teams/run.sh", os.X_OK))


class CommandHelpTest(unittest.TestCase):
    def test_every_command_has_gc_help_with_its_options(self):
        commands = sorted(c.parent.name for c in (PACK / "commands").glob("*/command.toml"))
        self.assertEqual(commands, ["add-member", "auth", "enroll", "members", "publish", "reply-current",
                                    "resubscribe", "start-chat", "status"])
        for name in commands:
            with self.subTest(command=name):
                declared = tomllib.loads((PACK / "commands" / name / "command.toml").read_text())
                self.assertEqual(declared["run"], f"../{name}.sh")
                self.assertTrue(os.access(PACK / "commands" / f"{name}.sh", os.X_OK))
                text = (PACK / "commands" / name / "help.md").read_text()
                usage = {"auth": "Usage: gc teams auth --check",
                         "enroll": "Usage: gc teams enroll --code <code> --name <box name>",
                         "resubscribe": "Usage: gc teams resubscribe",
                         "status": "Usage: gc teams status [--json]",
                         **SEND_USAGE, **CHAT_USAGE}[name]
                self.assertEqual(text.splitlines()[0], usage)


if __name__ == "__main__":
    unittest.main()
