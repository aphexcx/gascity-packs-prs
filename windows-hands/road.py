"""The road from this machine to the program on the PC: an SSH tunnel inside the office's own network.
The program listens on the PC's own loopback and nowhere else. This side holds a key pair whose secret half never leaves it; the PC gets the
public half. On the PC that key opens one thing, the program's port: no command, no file, no other port. The PC proves itself by the print
of its own key, which the person at the PC reads out once. On this side the tunnel ends in a socket file that only this user can open."""
import contextlib
import fcntl
import hashlib
import os
import re
import stat
import subprocess
import time

KEY, KNOWN = "road-key", "road-pc"
PRINT = re.compile(r"SHA256:[A-Za-z0-9+/]{43}")


class NoRoad(Exception):
    """The PC cannot be reached, or it is not the PC that was set up. The words are for the person."""


def run(words, wait=30):
    try:
        p = subprocess.run(words, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=wait)
    except FileNotFoundError:
        raise NoRoad("This machine has no %s." % words[0])
    except subprocess.TimeoutExpired:
        raise NoRoad("%s gave no answer in %d seconds." % (words[0], wait))
    return p.returncode, p.stdout.decode("utf-8", "replace"), p.stderr.decode("utf-8", "replace")


def public_key(folder):
    """Makes the key pair the first time. Returns the public half, which is no secret."""
    key = os.path.join(folder, KEY)
    if not os.path.exists(key):
        code, _, error = run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "windows-hands", "-f", key])
        if code:
            raise NoRoad("No key could be made: " + error.strip())
    with open(key + ".pub", encoding="ascii") as f:
        return " ".join(f.read().split()[:2]) + " windows-hands"


class Road:
    def __init__(self, folder, host, user, port, ssh_port=22):
        self.folder, self.host, self.user, self.port, self.ssh_port = folder, host, user, port, ssh_port
        # a socket's path has room for about 100 letters, so it does not lie in the city's folder
        self.short = "/tmp/windows-hands-%d-%s" % (os.getuid(), hashlib.sha256(os.path.realpath(folder).encode()).hexdigest()[:12])
        self.socket, self.control = os.path.join(self.short, "pc"), os.path.join(self.short, "ssh")

    def _ssh(self, *words):
        return ["ssh", "-F", "/dev/null", "-S", self.control, "-p", str(self.ssh_port), *words, "%s@%s" % (self.user, self.host)]

    def pin(self, said):
        """The print of the PC's key, as the person at the PC reads it out, against the one that answers there."""
        m = PRINT.search(said)
        if not m:
            raise NoRoad("The print has to look like SHA256: and 43 letters.")
        code, keys, _ = run(["ssh-keyscan", "-T", "10", "-p", str(self.ssh_port), "-t", "ed25519", self.host])
        lines = [line for line in keys.splitlines() if line and not line.startswith("#")]
        if code or len(lines) != 1:
            raise NoRoad("Nothing answers at %s. Is the PC on, in the same network, and is its last step done?" % self.host)
        path = os.path.join(self.folder, KNOWN)
        with open(path + ".new", "w", encoding="ascii") as f:
            f.write(lines[0] + "\n")
        code, seen, _ = run(["ssh-keygen", "-lf", path + ".new"])
        if code or m.group(0) not in seen.split():
            os.remove(path + ".new")
            raise NoRoad("Another machine answers at %s: its print is not the one that was read out at the PC. Nothing was sent to it." % self.host)
        self.close()  # a tunnel to the machine that was there before
        os.replace(path + ".new", path)

    def is_open(self):
        return os.path.exists(self.control) and run(self._ssh("-O", "check"))[0] == 0

    def open(self):
        """The path of the socket that leads to the program. Opens the tunnel when it is not there."""
        if not os.path.exists(os.path.join(self.folder, KNOWN)):
            raise NoRoad("The PC has not been set up yet: its print is missing (gc windows-hands setup --print).")
        with self._alone():
            return self._opened()

    @contextlib.contextmanager
    def _alone(self):
        """One that opens or closes at a time. Two at once take each other's sockets away, and then an ssh stays that nobody can reach any more.
        Never a long wait: each ssh in here has its own limit."""
        self._own_folder()
        with open(os.path.join(self.short, "lock"), "w") as f:
            fcntl.flock(f, fcntl.LOCK_EX)
            yield

    def _opened(self):
        if self.is_open():
            return self.socket
        for old in (self.socket, self.control):
            if os.path.lexists(old):
                os.remove(old)
        settings = {"BatchMode": "yes", "ConnectTimeout": "10", "ControlMaster": "yes", "ControlPersist": "yes", "ExitOnForwardFailure": "yes",
                    "GlobalKnownHostsFile": "/dev/null", "IdentitiesOnly": "yes", "PasswordAuthentication": "no", "ServerAliveCountMax": "3",
                    "ServerAliveInterval": "5", "StreamLocalBindMask": "0177", "StrictHostKeyChecking": "yes", "UpdateHostKeys": "no",
                    "UserKnownHostsFile": '"%s"' % os.path.join(self.folder, KNOWN), "IdentityAgent": "none"}
        words = [w for k, v in sorted(settings.items()) for w in ("-o", "%s=%s" % (k, v))]
        code, _, error = run(self._ssh("-f", "-N", "-i", os.path.join(self.folder, KEY), "-L", "%s:127.0.0.1:%d" % (self.socket, self.port), *words))
        for _ in range(20):
            if code or os.path.exists(self.socket):
                break
            time.sleep(0.1)
        if code or not os.path.exists(self.socket):
            why = error.strip().splitlines()
            raise NoRoad("The PC at %s does not let us in or is off: %s" % (self.host, why[-1] if why else "no reason given"))
        return self.socket

    def _own_folder(self):
        """/tmp belongs to everybody: a folder that somebody else laid there first is refused."""
        try:
            os.mkdir(self.short, 0o700)
        except FileExistsError:
            pass
        s = os.lstat(self.short)
        if not stat.S_ISDIR(s.st_mode) or s.st_uid != os.getuid() or stat.S_IMODE(s.st_mode) != 0o700:
            raise NoRoad("%s is not a folder of ours alone. Somebody has to look at it." % self.short)

    def close(self):
        if not os.path.isdir(self.short):
            return  # none was ever opened
        with self._alone():
            if os.path.exists(self.control):
                run(self._ssh("-O", "exit"))
