"""A small stand-in for Windows-MCP on the PC: the same protocol, through a socket file, over a form that Windows cannot read.
Its fields behave like the ones on the test laptop: typing goes in where the click landed, and the program's own "clear" does nothing."""
import base64
import http.server
import json
import os
import socketserver
import tempfile
import threading

LOOK = """    Cursor Position: (10, 10)
Coordinate Scale: %(scale)s
    Focused Window:
    Name    Depth  Status      Width    Height    Handle
------  -------  --------  -------  --------  --------
%(front)s        1  Normal         900       600     70000


UI Tree:
desktop
├── window "%(front)s"
│   └── text "%(seen)s"
"""
PICTURE = b"\x89PNG the screen"
SAFE = ["App", "Click", "Clipboard", "ControlStatus", "Move", "Shortcut", "Snapshot", "Type"]


class FakePC:
    def __init__(self):
        self.front, self.seen, self.scale = "Demo Clinic - Register", "DEMO DATA", "2.0"
        self.fields = {(100, 100): "", (100, 200): "", (100, 300): ""}
        self.tools, self.policy, self.idle, self.enabled = list(SAFE), "strict", 30.0, True
        self.state, self.count, self.clipboard, self.can_copy = "ready", 1, "", True
        self.focus, self.selected, self.calls, self.before = None, "", [], {}
        self.garbage, self.refuses = None, None  # an answer that is no JSON; the program's own refusal
        self.folder = tempfile.TemporaryDirectory(prefix="wh", dir="/tmp")
        self.path = os.path.join(self.folder.name, "pc")
        pc = self

        class Answer(http.server.BaseHTTPRequestHandler):
            def do_POST(self):
                body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                if "id" not in body:
                    self.send_response(202)
                    self.end_headers()
                    return
                result = pc.answer(body["method"], body["params"])
                if result is None:  # the line breaks
                    self.close_connection = True
                    return
                answer = {"error": {"message": pc.refuses}} if pc.refuses else {"result": result}
                out = ("event: message\ndata: %s\n\n" % (pc.garbage or json.dumps({"jsonrpc": "2.0", "id": body["id"], **answer}))).encode()
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.send_header("Content-Length", str(len(out)))
                self.end_headers()
                self.wfile.write(out)

            def address_string(self):
                return "socket"

            def log_message(self, *a):
                pass

        class Server(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
            daemon_threads = True

        self.server = Server(self.path, Answer)
        threading.Thread(target=self.server.serve_forever, args=(0.02,), daemon=True).start()

    def close(self):
        self.server.shutdown()
        self.server.server_close()
        self.folder.cleanup()

    def acts(self):
        return [(t, a) for t, a in self.calls if t not in ("ControlStatus", "Snapshot")]

    def now(self, state):
        if state != self.state:
            self.state, self.count = state, self.count + 1

    def answer(self, method, params):
        if method == "initialize":
            return {"serverInfo": {"name": "windows-mcp"}}
        if method == "tools/list":
            return {"tools": [{"name": n} for n in self.tools]}
        tool, a = params["name"], params["arguments"]
        self.calls.append((tool, a))
        if tool not in ("ControlStatus", "Snapshot"):  # before: what happens while act number N runs
            for happens in self.before.pop(len(self.acts()), []):
                if happens() == "the line breaks":
                    return None
        if tool == "ControlStatus":
            if a.get("release") and self.state == "ai":
                self.now("ready")
            return self.say(json.dumps({"state": self.state, "generation": self.count, "enabled": self.enabled, "policy": self.policy,
                                        "idle_timeout_seconds": self.idle}))
        if self.state == "user":
            return self.say("%s: USER_CONTROL: user" % tool, error=True)
        self.now("ai")
        if tool == "Snapshot":
            return self.say(LOOK % vars(self), picture=PICTURE)
        try:
            return self.say(getattr(self, "on_" + tool.lower())(a))
        except ZeroDivisionError:
            return self.say("Error in the window %s" % self.front, error=True)

    @staticmethod
    def say(text, error=False, picture=None):
        content = [{"type": "text", "text": text}]
        if picture:
            content.append({"type": "image", "mimeType": "image/png", "data": base64.b64encode(picture).decode()})
        return {"isError": error, "content": content}

    def on_click(self, a):
        self.focus, self.selected = tuple(a["loc"]), ""
        return "Single left clicked."

    def on_app(self, a):
        self.front = "Demo Clinic - Register"
        return "Switched."

    def on_type(self, a):
        self.on_click(a)
        if self.focus in self.fields:
            old = self.fields[self.focus]
            middle = max(len(old) - 1, 0)
            self.fields[self.focus] = old[:middle] + a["text"] + old[middle:]
        return "Typed."

    def on_shortcut(self, a):
        chord, held = a["shortcut"], self.fields.get(self.focus, "")
        if chord in ("shift+end", "shift+home"):
            self.selected = held
        elif chord == "delete" and self.selected:
            self.fields[self.focus], self.selected = "", ""
        elif chord == "ctrl+c" and self.selected and self.can_copy:
            self.clipboard = self.selected
        elif chord in ("home", "end"):
            self.selected = ""
        return "Pressed %s." % chord

    def on_clipboard(self, a):
        if a["mode"] == "set":
            self.clipboard = a["text"]
            return "Clipboard set to: " + a["text"]
        return "Clipboard content:\n" + self.clipboard
