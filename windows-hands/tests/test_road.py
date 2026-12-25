"""The road against a real SSH server on this machine, with the very settings and the very key line that the sheet puts on the PC."""
import getpass
import http.server
import os
import re
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path[:0] = [str(HERE.parent), str(HERE)]

import road  # noqa: E402
import sheet  # noqa: E402
import wire  # noqa: E402

SSHD = shutil.which("sshd") or "/usr/sbin/sshd"


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


class Program(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200)
        self.send_header("Content-Length", "11")
        self.end_headers()
        self.wfile.write(b"the program")

    def log_message(self, *a):
        pass


@unittest.skipUnless(os.path.exists(SSHD) and shutil.which("ssh"), "no SSH server on this machine")
class TheRoad(unittest.TestCase):
    def setUp(self):
        t = tempfile.TemporaryDirectory()
        self.addCleanup(t.cleanup)
        self.here, self.there = Path(t.name, "here"), Path(t.name, "pc")
        self.here.mkdir(mode=0o700)
        self.there.mkdir(mode=0o700)
        self.programs = [http.server.ThreadingHTTPServer(("127.0.0.1", 0), Program) for _ in range(2)]
        for p in self.programs:
            threading.Thread(target=p.serve_forever, args=(0.02,), daemon=True).start()
            self.addCleanup(p.server_close)
            self.addCleanup(p.shutdown)
        self.port, self.other_port = (p.server_address[1] for p in self.programs)
        self.ssh_port = free_port()
        self.road = road.Road(str(self.here), "127.0.0.1", getpass.getuser(), self.port, self.ssh_port)
        self.addCleanup(self.road.close)
        self.start_sshd(sheet.for_the_pc({"host": "192.168.1.40", "user": getpass.getuser(), "from_mac": "127.0.0.1", "port": self.port, "windows": ["Demo"],
                                          "demo": "DEMO", "alone_and_made_up": {"who": "Sam", "words": "all made up", "at": "now"}},
                                         road.public_key(str(self.here))))

    def start_sshd(self, text):
        """Takes the settings and the key line out of the sheet. Changed for this machine: where the files lie, the port, no PAM."""
        self.sheet = text
        lines = re.findall(r"'([^']*)'", re.search(r"@\(\$mine, (.*?)\) \| Set-Content", text).group(1))
        key_line = re.search(r"^'(restrict,.*)' \| Set-Content", text, re.M).group(1)
        (self.there / "key").write_text(key_line + "\n")
        os.chmod(self.there / "key", 0o600)
        subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", str(self.there / "host")], check=True)
        lines = [line.replace("__PROGRAMDATA__/ssh/windows_hands_key", str(self.there / "key")).replace("ListenAddress 0.0.0.0", "ListenAddress 127.0.0.1")
                 for line in lines]
        lines += ["Port %d" % self.ssh_port, "HostKey %s" % (self.there / "host"), "PidFile none", "StrictModes no", "UsePAM no"]
        (self.there / "sshd_config").write_text("\n".join(lines) + "\n")
        self.sshd = subprocess.Popen([SSHD, "-D", "-e", "-f", str(self.there / "sshd_config")], stderr=subprocess.DEVNULL)
        self.addCleanup(self.sshd.wait)
        self.addCleanup(self.sshd.terminate)
        for _ in range(100):
            with socket.socket() as s:
                if s.connect_ex(("127.0.0.1", self.ssh_port)) == 0:
                    break
            time.sleep(0.05)
        else:
            self.fail("the SSH server did not start with the sheet's settings")
        said = subprocess.run(["ssh-keygen", "-lf", str(self.there / "host.pub")], check=True, stdout=subprocess.PIPE).stdout.decode()
        self.print = said.split()[1]

    def get(self, path):
        c = wire._Socket(path, 10)
        try:
            c.request("GET", "/")
            return c.getresponse().read()
        finally:
            c.close()

    def ssh(self, *words, key=None):
        """The same key, used by somebody who wants more than the road."""
        return subprocess.run(["ssh", "-F", "/dev/null", "-p", str(self.ssh_port), "-i", key or str(self.here / road.KEY), "-o", "BatchMode=yes",
                               "-o", "IdentitiesOnly=yes", "-o", "IdentityAgent=none", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
                               "-o", "GlobalKnownHostsFile=/dev/null", "-o", "ConnectTimeout=10", *words], stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                              stderr=subprocess.PIPE, timeout=30)

    def test_the_road_leads_to_the_program_and_closes(self):
        self.road.pin("it says " + self.print)
        path = self.road.open()
        self.assertEqual(self.get(path), b"the program")
        self.assertEqual(self.road.open(), path)  # the same road again, no second one
        self.assertEqual(os.stat(path).st_mode & 0o077, 0)
        self.road.close()
        self.assertFalse(self.road.is_open())
        with self.assertRaises(OSError):
            self.get(path)
        self.assertEqual(self.get(self.road.open()), b"the program")

    def test_a_road_that_died_is_opened_again(self):
        self.road.pin(self.print)
        self.road.open()
        subprocess.run(self.road._ssh("-O", "exit"), stderr=subprocess.DEVNULL)
        Path(self.road.socket).touch()  # what a killed tunnel leaves behind
        self.assertEqual(self.get(self.road.open()), b"the program")

    def together(self, first, second):
        """second begins at the moment when first starts its ssh. What each of them ended with."""
        run, threads, ends = road.run, [], {}

        def go(name, what):
            try:
                ends[name] = what()
            except Exception as e:
                ends[name] = e

        def slowly(words, wait=30):
            if "-f" in words and not threads:
                threads.append(threading.Thread(target=go, args=("second", second)))
                threads[0].start()
                threads[0].join(1.5)
            return run(words, wait)
        with mock.patch.object(road, "run", slowly):
            go("first", first)
            threads[0].join(30)
        return ends

    def left_over(self):
        """Every ssh that still holds a tunnel of this road, three seconds after the last word: one that was told to go takes a moment."""
        for _ in range(30):
            there = subprocess.run(["pgrep", "-f", self.road.short], stdout=subprocess.PIPE).stdout.decode().split()
            if not there:
                break
            time.sleep(0.1)
        return there

    def test_two_that_open_at_once_get_one_road(self):
        self.road.pin(self.print)
        ends = self.together(self.road.open, self.road.open)
        self.assertEqual(ends, {"first": self.road.socket, "second": self.road.socket})
        self.assertEqual(self.get(self.road.socket), b"the program")
        self.road.close()
        self.assertEqual(self.left_over(), [])

    def test_a_road_that_is_just_being_opened_is_closed_too(self):
        self.road.pin(self.print)
        self.together(self.road.open, self.road.close)
        self.assertFalse(self.road.is_open())
        self.assertEqual(self.left_over(), [])

    def test_not_without_the_print(self):
        with self.assertRaisesRegex(road.NoRoad, "print is missing"):
            self.road.open()

    def test_another_machine_in_its_place(self):
        other = "SHA256:" + "A" * 43
        with self.assertRaisesRegex(road.NoRoad, "Another machine"):
            self.road.pin(other)
        self.assertFalse((self.here / road.KNOWN).exists())
        with self.assertRaisesRegex(road.NoRoad, "43 letters"):
            self.road.pin("SHA256:short")

    def test_a_pc_whose_key_changed_gets_nothing(self):
        self.road.pin(self.print)
        subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", str(self.there / "new")], check=True)
        host = (self.here / road.KNOWN).read_text().split()[0]
        (self.here / road.KNOWN).write_text(host + " " + (self.there / "new.pub").read_text())
        with self.assertRaises(road.NoRoad):
            self.road.open()

    def test_a_print_of_some_other_address_is_no_print(self):
        self.road.pin(self.print)
        line = (self.here / road.KNOWN).read_text().split(None, 1)
        (self.here / road.KNOWN).write_text("[192.168.1.77]:22 " + line[1])
        with self.assertRaises(road.NoRoad):
            self.road.open()

    def test_the_one_port_is_named_twice(self):
        """In the server's settings and in the key's own line: each holds when the other is lost."""
        self.assertIn("'PermitOpen 127.0.0.1:%d'" % self.port, self.sheet)
        self.assertIn('restrict,port-forwarding,permitopen="127.0.0.1:%d",command="exit" ssh-ed25519 ' % self.port, self.sheet)

    def test_the_key_opens_nothing_else(self):
        target = "%s@127.0.0.1" % getpass.getuser()
        command = self.ssh(target, "echo here")
        self.assertNotEqual(command.returncode, 0)
        self.assertNotIn(b"here", command.stdout)
        self.assertEqual(self.ssh("-W", "127.0.0.1:%d" % self.port, target).returncode, 0)  # the one door
        self.assertNotEqual(self.ssh("-W", "127.0.0.1:%d" % self.other_port, target).returncode, 0)
        back = free_port()
        self.assertNotEqual(self.ssh("-N", "-o", "ExitOnForwardFailure=yes", "-R", "%d:127.0.0.1:22" % back, target).returncode, 0)

    def test_no_other_way_is_left_open(self):
        """PermitOpen speaks of ports only: a socket file (on Windows a named pipe) is a way of its own, there and back. A server that runs without
        root, as here, shuts that way by itself, so here its settings are asked. That the way is shut was seen on a Windows (README)."""
        said = subprocess.run([SSHD, "-T", "-f", str(self.there / "sshd_config")], check=True, stdout=subprocess.PIPE).stdout.decode().splitlines()
        shut = ["allowstreamlocalforwarding no", "allowtcpforwarding local", "permitlisten none", "permitopen 127.0.0.1:%d" % self.port, "permittunnel no",
                "x11forwarding no", "allowagentforwarding no", "gatewayports no", "permittty no", "maxsessions 0", "passwordauthentication no"]
        self.assertEqual([line for line in shut if line not in said], [])

    def test_another_key_opens_nothing(self):
        other = str(self.here / "other")
        subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", other], check=True)
        self.assertNotEqual(self.ssh("-W", "127.0.0.1:%d" % self.port, "%s@127.0.0.1" % getpass.getuser(), key=other).returncode, 0)

    def test_a_folder_in_tmp_that_is_not_ours_alone(self):
        self.road.pin(self.print)
        os.mkdir(self.road.short)
        os.chmod(self.road.short, 0o755)
        self.addCleanup(os.rmdir, self.road.short)
        with self.assertRaisesRegex(road.NoRoad, "ours alone"):
            self.road.open()


class TheSheets(unittest.TestCase):
    """What the two blocks do in which order. They ran on a throwaway Windows (README); here nobody can run them."""

    def test_the_wall_stands_before_the_server_is_there_and_falls_after_it(self):
        text = sheet.for_the_pc({"host": "192.168.1.40", "user": "Hands", "from_mac": "192.168.1.20", "port": 8000, "windows": ["Demo"], "demo": "DEMO",
                                 "alone_and_made_up": {"who": "Sam", "words": "all made up", "at": "now"}}, "ssh-ed25519 AAAA windows-hands")
        self.assertEqual(text.count('-RemoteAddress "0.0.0.0-192.168.1.19", "192.168.1.21-255.255.255.255"'), 2)
        self.assertLess(text.rindex("192.168.1.21-255.255.255.255"), text.index("Add-WindowsCapability"))
        self.assertLess(sheet.ROAD_OFF.index("Remove-WindowsCapability"), sheet.ROAD_OFF.index("Remove-NetFirewallRule"))

    def test_new_settings_are_tried_before_they_take_the_place_of_the_old_ones(self):
        on = sheet.ROAD
        self.assertIn('sshd.exe" -t -f "$ssh\\sshd_config.new"', on)
        self.assertLess(on.index("-t -f"), on.index("Move-Item"))
        self.assertLess(on.rindex("Move-Item"), on.index("Restart-Service"))
        self.assertNotIn('Set-Content "$ssh\\sshd_config"', on)

    def test_who_may_write_beside_the_settings_and_read_the_keys(self):
        """Seen on a Windows that never had the server: a folder that we make lets every user add files, and a key that we make keeps a right for the
        person who pastes the block. The server does not start with such a key."""
        on = sheet.ROAD
        folder = on.index('Only $ssh "(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;AU)"')
        self.assertLess(on.index("New-Item -ItemType Directory"), folder)
        self.assertLess(folder, on.index("Set-Content"))
        self.assertLess(on.index('.new" -ErrorAction SilentlyContinue'), on.index("Set-Content"))  # what somebody laid there before is not written on
        keys = on.index('Get-ChildItem "$ssh\\ssh_host_*_key", "$ssh\\windows_hands_key.new" | ForEach-Object { Only $_.FullName "(A;;FA;;;SY)(A;;FA;;;BA)" }')
        self.assertLess(on.index("ssh-keygen.exe"), keys)
        self.assertLess(keys, on.index("Move-Item"))

    def test_what_the_first_sheet_set_the_last_one_sets_back(self):
        off = sheet.off_the_pc()
        for name in re.findall(r"setx (\w+)", sheet.ON):
            self.assertIn("reg delete HKCU\\Environment /v %s /f" % name, off)
        self.assertEqual(off.count("reg delete"), 4)
        for word in ("screen timeout", "screen saver", "uv python uninstall 3.14", '"%USERPROFILE%\\.local\\bin\\uv*.exe"', "ssh_host_"):
            self.assertIn(word, off)


if __name__ == "__main__":
    unittest.main()
