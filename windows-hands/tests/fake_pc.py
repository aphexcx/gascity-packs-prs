"""A small stand-in for Windows-MCP on the PC: the same protocol, through a socket file, over a form that Windows cannot read.
Its fields behave like the ones on the test laptop: typing goes in where the click landed, and the program's own "clear" does nothing. They have
a caret, and Home, End and the two with Shift move it as Windows does."""
import base64
import http.server
import json
import os
import socketserver
import struct
import tempfile
import threading
import zlib

LOOK = """    Cursor Position: (10, 10)
Coordinate Scale: %(scale)s
Visible Displays: 0:DISPLAY1 (0,0,900,600) primary

    Active Desktop:
    Name
---------
Desktop 1

    Focused Window:
    Name    Depth  Status      Width    Height    Handle
------  -------  --------  -------  --------  --------
%(front)s        1  Normal         900       600     70000

    Opened Windows:
    Name    Depth  Status      Width    Height    Handle
------  -------  --------  -------  --------  --------
%(behind)s        4  Minimized      900       600     70001


UI Tree:
desktop
├── window "%(front)s"
│   └── text "%(seen)s"
├── window "Taskbar"
│   └── button "%(behind)s"
└── window ""
"""
PICTURE = b"\x89PNG the screen"
SAFE = ["App", "Click", "Clipboard", "ControlStatus", "Move", "Screenshot", "Shortcut", "Snapshot", "Type"]


def png(row, height=2):
    """A small grey picture, each row the same, the second one stored as the difference to the first."""
    def chunk(kind, body):
        return struct.pack(">I", len(body)) + kind + body + struct.pack(">I", zlib.crc32(kind + body))
    data = b"\0" + bytes(row) + (b"\2" + bytes(len(row))) * (height - 1)
    return b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", len(row), height, 8, 0, 0, 0, 0)) + chunk(b"IDAT", zlib.compress(data)) + chunk(b"IEND", b"")


class FakePC:
    def __init__(self):
        self.front, self.seen, self.scale = "Demo Clinic - Register", "DEMO DATA", "2.0"
        self.behind, self.can_be_seen, self.looks_at_the_line = "Notepad", True, 0
        self.fields = {(100, 100): "", (100, 200): "", (100, 300): ""}
        self.tools, self.policy, self.idle, self.enabled = list(SAFE), "strict", 30.0, True
        self.state, self.count, self.clipboard, self.can_copy = "ready", 1, "", True
        self.focus, self.caret, self.mark, self.calls, self.before = None, 0, 0, [], {}  # selected is what lies between mark and caret
        self.completes = ""  # what a field adds by itself to the right of the caret after typing
        self.garbage, self.refuses = None, None  # an answer of another kind, a text or a function of the question; the program's own refusal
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
                odd = pc.garbage(body) if callable(pc.garbage) else pc.garbage
                if odd == 202:
                    self.send_response(202)
                    self.end_headers()
                    return
                out = ("event: message\ndata: %s\n\n" % (odd or json.dumps({"jsonrpc": "2.0", "id": body["id"], **answer}))).encode()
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
            return self.say((LOOK % vars(self)).replace("Coordinate Scale: None\n", ""), picture=PICTURE)
        if tool == "Screenshot":
            if not self.can_be_seen:
                return self.say("Error capturing screenshot: screen grab failed. Please try again.")
            self.looks_at_the_line += 1
            row = [255] * 120
            row[0:2] = [0, 0] if self.looks_at_the_line % 2 else [255, 255]  # the caret blinks
            for i in range(5 * len(self.selected)):  # five columns for a letter, blanks too
                row[i] = 90
            return self.say("one line of the screen", picture=png(row))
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

    @property
    def held(self):
        return self.fields.get(self.focus, "")

    @property
    def selected(self):
        return self.held[min(self.mark, self.caret):max(self.mark, self.caret)]

    def on_click(self, a):
        self.focus = tuple(a["loc"])
        self.caret = self.mark = max(len(self.held) - 1, 0)
        return "Single left clicked."

    def on_app(self, a):
        self.front = "Demo Clinic - Register"
        return "Switched."

    def on_type(self, a):
        self.on_click(a)
        if self.focus in self.fields:
            self.fields[self.focus] = self.held[:self.caret] + a["text"] + self.completes + self.held[self.caret:]
            self.caret = self.mark = self.caret + len(a["text"])
        return "Typed."

    def on_shortcut(self, a):
        chord = a["shortcut"]
        if chord in ("home", "end", "shift+home", "shift+end"):
            self.caret = len(self.held) if chord.endswith("end") else 0
            if "shift" not in chord:
                self.mark = self.caret
        elif chord == "delete" and self.selected:
            i, j = sorted((self.mark, self.caret))
            self.fields[self.focus] = self.held[:i] + self.held[j:]
            self.caret = self.mark = i
        elif chord == "ctrl+c" and self.selected and self.can_copy:
            self.clipboard = self.selected
        return "Pressed %s." % chord

    def on_clipboard(self, a):
        if a["mode"] == "set":
            self.clipboard = a["text"]
            return "Clipboard set to: " + a["text"]
        return "Clipboard content:\n" + self.clipboard
