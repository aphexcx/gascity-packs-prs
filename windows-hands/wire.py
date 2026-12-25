"""Talks to Windows-MCP (MCP over HTTP) through the socket file at this end of the road. Plain Python 3.9, nothing to install."""
import base64
import functools
import http.client
import json
import socket

STRONG = {"PowerShell", "Registry", "FileSystem"}  # never on offer: with them a wrong step reaches the whole PC
WAIT = 60


class Refused(Exception):
    """The program answered that it will not or cannot."""


def understood(f):
    """An answer of another shape than the protocol's is a refusal in words, not a crash."""
    @functools.wraps(f)
    def asked(*a, **k):
        try:
            return f(*a, **k)
        except (AttributeError, KeyError, TypeError) as e:
            raise Refused("an answer that nobody here understands (%s)" % type(e).__name__)
    return asked


class _Socket(http.client.HTTPConnection):
    def __init__(self, path, wait):
        super().__init__("localhost", timeout=wait)
        self.path = path

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(self.path)


class Wire:
    def __init__(self, path, port, wait=WAIT):
        self.path, self.port, self.wait, self.session, self.n = path, port, wait, None, 0
        self._ask("initialize", {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "windows-hands", "version": "1"}})
        self._post({"jsonrpc": "2.0", "method": "notifications/initialized"})

    def _post(self, body):
        c = _Socket(self.path, self.wait)
        # the program answers only calls that name localhost
        head = {"Host": "localhost:%d" % self.port, "Content-Type": "application/json", "Accept": "application/json, text/event-stream"}
        if self.session:
            head.update({"Mcp-Session-Id": self.session, "MCP-Protocol-Version": "2025-06-18"})
        try:
            c.request("POST", "/mcp", json.dumps(body).encode(), head)
            r = c.getresponse()
            self.session = r.getheader("Mcp-Session-Id") or self.session
            if r.status == 202:
                return None
            if r.status != 200:
                raise Refused("HTTP %d" % r.status)
            if "text/event-stream" not in (r.getheader("Content-Type") or ""):
                return json.loads(r.read())
            data = []
            while True:  # an event can take many lines; ours is the one that carries our number
                line = r.readline()
                if not line:
                    raise ConnectionError("the answer ended early")
                line = line.decode("utf-8").rstrip("\r\n")
                if line.startswith("data:"):
                    data.append(line[5:].lstrip())
                elif not line and data:
                    d = json.loads("\n".join(data))
                    data = []
                    if d.get("id") == body.get("id"):
                        return d
        finally:
            c.close()

    @understood
    def _ask(self, method, params):
        self.n += 1
        d = self._post({"jsonrpc": "2.0", "id": self.n, "method": method, "params": params})
        if "error" in d:
            raise Refused(json.dumps(d["error"])[:400])
        return d["result"]

    @understood
    def tools(self):
        names, cursor = set(), None
        while True:
            r = self._ask("tools/list", {"cursor": cursor} if cursor else {})
            names |= {t["name"] for t in r["tools"]}
            cursor = r.get("nextCursor")
            if not cursor:
                return names

    @understood
    def call(self, tool, args):
        """(is_error, text, picture or None)"""
        r = self._ask("tools/call", {"name": tool, "arguments": args})
        text = "\n".join(c.get("text", "") for c in r.get("content", []) if c.get("type") != "image")
        pictures = [base64.b64decode(c["data"]) for c in r.get("content", []) if c.get("type") == "image"]
        return bool(r.get("isError")), text, pictures[-1] if pictures else None
