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
%(front)s        %(depth)d  Normal         900       600     70000

    Opened Windows:
    Name    Depth  Status      Width    Height    Handle
------  -------  --------  -------  --------  --------
%(behind)s        %(behind_depth)d  %(behind_status)s      900       600     70001


UI Tree:
desktop
%(branch)s├── window "Taskbar"
│   └── button "%(behind)s"
└── window ""
"""
CUT = ("\n\n... [truncated: reached the %d-element capture limit — some elements were not visited. Narrow the view (filter by window, scroll to the area of "
       "interest, use_dom=True for a browser page) or raise WINDOWS_MCP_MAX_TREE_ELEMENTS for a complete tree.]")
LEFT_OUT = ('\n\n... [incomplete: 1 window failed UI Automation capture ("%s" (handle 70000)) — elements from unresponsive or busy windows are omitted. Retry once '
            "the window finishes loading, raise WINDOWS_MCP_UIA_TRANSACTION_TIMEOUT_MS, or set WINDOWS_MCP_EXCLUDE_PROCESSES to skip it.]")
ACTIONS = {"edit": "fill", "check box": "toggle", "combo box": "select", "radio button": "select", "slider": "slide", "document": "scroll"}
NO_PLACE = ("group", "menu bar", "pane", "region", "tab", "text", "tool bar")  # what only holds others, and a page's own text
PICTURE = b"\x89PNG the screen"
SAFE = ["App", "Click", "Clipboard", "ControlStatus", "Move", "Screenshot", "Shortcut", "Snapshot", "Type"]


def png(row, height=2):
    """A small grey picture, each row the same, the second one stored as the difference to the first."""
    def chunk(kind, body):
        return struct.pack(">I", len(body)) + kind + body + struct.pack(">I", zlib.crc32(kind + body))
    data = b"\0" + bytes(row) + (b"\2" + bytes(len(row))) * (height - 1)
    return b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", len(row), height, 8, 0, 0, 0, 0)) + chunk(b"IDAT", zlib.compress(data)) + chunk(b"IEND", b"")


def has(kind, name="", value="", *marks, words=None, inside=()):
    """One thing of a form as Windows has it. words: those of its text that can be seen, each of them an element for the program; a page's fields give none."""
    if words is None:
        words = value.split() if kind in ("edit", "document") and "password" not in marks else ()
    return {"kind": kind, "name": name, "value": value, "marks": marks, "words": words, "inside": inside}


def rows(things):
    """What Windows-MCP 0.9.1 makes of them (tests/recorded, and its tree/service.py and tree/views.py): a thing without a name has no line of its own, only
    its words and what it holds do; what only holds others is left out when it holds nothing; an empty value is not shown. The value of a password box is
    whatever Windows gives, nothing in the recorded page."""
    out = []
    for t in things:
        words = [('[#0] (5,5) word "%s"  [action: click]' % word, ()) for word in t["words"]]
        first = [m for m in t["marks"] if m in ("focused", "password")]
        value = ['value:"%s"' % t["value"].strip()] if t["value"].strip() else []
        marks = first + value + [m for m in t["marks"] if m not in first]
        line = '%s "%s"' % (t["kind"], t["name"].strip())
        if t["kind"] not in NO_PLACE:
            line = "[#0] (5,5) %s  [action: %s]%s" % (line, ACTIONS.get(t["kind"], "click"), "".join("  [%s]" % m for m in marks))
        inside, holds = rows(t["inside"]), t["kind"] in NO_PLACE and t["kind"] != "text"
        if holds and t["name"].strip():
            out += [(line, inside)] if inside else []
        else:  # what it holds and its words stand before it
            out += inside + words + ([(line, ())] if t["name"].strip() else [])
    return out


def within(these, limit):
    """What the program has when it stops: it walks from the last to the first, and what only holds others does not count. And how many that are."""
    kept, n = [], 0
    for line, inside in reversed(these):
        if n >= limit:
            break
        more = 1
        if inside:
            inside, more = within(inside, limit - n)
        kept.append((line, inside))
        n += more
    return kept[::-1], n


def draw(these, before="│   "):
    out = []
    for i, (line, inside) in enumerate(these):
        last = i == len(these) - 1
        out.append(before + ("└── " if last else "├── ") + line.replace("\r", "\\r").replace("\n", "\\n") + "\n")
        out += draw(inside, before + ("    " if last else "│   "))
    return out


class FakePC:
    def __init__(self):
        self.front, self.seen, self.scale = "Demo Clinic - Register", "DEMO DATA", "2.0"
        self.behind, self.can_be_seen, self.looks_at_the_line = "Notepad", True, 0
        self.behind_depth, self.behind_status = 4, "Minimized"  # less than depth: it lies on top of the one in front, as a dialog does
        self.depth, self.form, self.limit, self.in_time = 1, None, 500, True  # form: what the window in front holds (has), in place of the words in seen
        self.recorded, self.reason = None, None  # an answer in place of every look; the program's own words for why it cannot work
        self.behind_a_look = lambda: None  # what happens right after the program has looked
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

    def look(self, picture):
        if self.recorded:
            return self.say(self.recorded)
        these = rows(self.form) if self.form is not None else [('text "%s"' % self.seen, ())]
        kept, n = within(these, self.limit)
        cut = self.in_time and n >= self.limit
        text = LOOK % {**vars(self), "branch": '├── window "%s"\n%s' % (self.front, "".join(draw(kept))) if self.in_time else ""}
        if cut:  # it comes to no other window then
            text = text.partition("├── window")[0] + '└── window "%s"\n%s' % (self.front, "".join(draw(kept, "    ")))
        text = text.replace("Coordinate Scale: None\n", "").rstrip("\n") + (CUT % self.limit if cut else "") + ("" if self.in_time else LEFT_OUT % self.front)
        if picture:
            return self.say(text, picture=PICTURE)
        return self.say(json.dumps(["\n" + "\n".join(line for line in text.split("\n") if not line.startswith("Coordinate Scale: "))]))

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
                                        "idle_timeout_seconds": self.idle, **({"reason": self.reason} if self.reason else {})}))
        if self.state in ("user", "unavailable") and not self.recorded:  # unavailable: the PC is locked, or Windows asks for more rights
            return self.say("%s: %s: %s" % (tool, "USER_CONTROL" if self.state == "user" else "CONTROL_UNAVAILABLE", self.state), error=True)
        self.now("ai")
        if tool == "Snapshot":
            said = self.look(a.get("use_vision"))
            self.behind_a_look()
            return said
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
