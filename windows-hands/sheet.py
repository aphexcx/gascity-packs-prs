"""The two sheets for the person at the PC: what goes on it, and what comes off again. Filled in by gc windows-hands setup and end.
They hold no secret: the key in them is the public half."""

ROAD = r'''& {
$ErrorActionPreference = "Stop"
$ssh = "$env:ProgramData\ssh"; $exe = "$env:WINDIR\System32\OpenSSH"; $mine = "# windows-hands"
if ((Test-Path "$ssh\sshd_config") -and ((Get-Content "$ssh\sshd_config" -TotalCount 1) -ne $mine)) { throw "This PC has an SSH server of its own already. Stop here and tell us." }
if ((Get-WindowsCapability -Online -Name OpenSSH.Server~~~~0.0.1.0).State -ne "Installed") { Add-WindowsCapability -Online -Name OpenSSH.Server~~~~0.0.1.0 | Out-Null }
if (Get-NetFirewallRule -Name OpenSSH-Server-In-TCP -ErrorAction SilentlyContinue) { Set-NetFirewallRule -Name OpenSSH-Server-In-TCP -RemoteAddress %(from_mac)s }
else { New-NetFirewallRule -Name OpenSSH-Server-In-TCP -DisplayName "OpenSSH Server (sshd)" -Direction Inbound -Protocol TCP -LocalPort 22 -Action Allow -RemoteAddress %(from_mac)s | Out-Null }
New-Item -ItemType Directory -Force $ssh | Out-Null
@($mine, 'ListenAddress 0.0.0.0', 'AuthenticationMethods publickey', 'PubkeyAuthentication yes', 'PasswordAuthentication no', 'AuthorizedKeysFile __PROGRAMDATA__/ssh/windows_hands_key', 'AllowUsers %(user)s@%(from_mac)s', 'AllowTcpForwarding local', 'PermitOpen 127.0.0.1:%(port)d', 'AllowAgentForwarding no', 'GatewayPorts no', 'PermitTTY no', 'MaxSessions 0', 'ForceCommand exit') | Set-Content "$ssh\sshd_config" -Encoding ascii
'restrict,port-forwarding,permitopen="127.0.0.1:%(port)d",command="exit" %(public)s' | Set-Content "$ssh\windows_hands_key" -Encoding ascii
icacls "$ssh\windows_hands_key" /inheritance:r /grant "*S-1-5-32-544:F" /grant "*S-1-5-18:F" | Out-Null
if (-not (Test-Path "$ssh\ssh_host_ed25519_key")) { & "$exe\ssh-keygen.exe" -A | Out-Null }
& "$exe\sshd.exe" -t
if ($LASTEXITCODE -ne 0) { throw "The settings of the SSH server are not right. Send a photo of this window." }
Set-Service sshd -StartupType Automatic
Restart-Service sshd
"THE ROAD IS OPEN. Read out this line:"
(& "$exe\ssh-keygen.exe" -lf "$ssh\ssh_host_ed25519_key.pub").Split(" ")[1]
}'''

ROAD_OFF = r'''& {
$ErrorActionPreference = "Stop"
$ssh = "$env:ProgramData\ssh"
if ((Get-Content "$ssh\sshd_config" -TotalCount 1) -ne "# windows-hands") { throw "This SSH server is not ours. Stop here and tell us." }
Stop-Service sshd
Set-Service sshd -StartupType Disabled
Remove-Item "$ssh\windows_hands_key", "$ssh\sshd_config"
Remove-WindowsCapability -Online -Name OpenSSH.Server~~~~0.0.1.0 | Out-Null
Remove-NetFirewallRule -Name OpenSSH-Server-In-TCP -ErrorAction SilentlyContinue
"THE ROAD IS GONE"
}'''

ON = '''# One PC for the assistant's hands

For the person who looks after the PC. About 40 minutes. You need the PC, its administrator's password, and somebody who can write to the assistant.

**This PC has to be one that nobody else uses while the assistant works, and it holds made-up data only.** No real patients, customers or orders, and no way from it to a program that has them. If the maker's demo lies beside the real data, stop here and ask us first. "%(words)s" (%(who)s, %(at)s)

Whatever the assistant looks at on this PC goes to the company that runs its model.

It works only while one of these windows is in front, and only while these words can be read on the screen: %(windows)s; "%(demo)s".

## 1. The PC

1. Windows 10 or 11, up to date, with one ordinary local user named `%(user)s`, not an administrator and not a Microsoft or Entra account.
2. The PC keeps the address %(host)s, and the assistant's machine keeps %(from_mac)s. Your router or your IT sets that.
3. Signed in as `%(user)s`: in the lock screen settings the screen timeout is "Never" and the screen saver "(None)".

## 2. The program, signed in as %(user)s

It is Windows-MCP 0.9.1, a public program: https://github.com/CursorTouch/Windows-MCP

Press the Windows key, type `cmd`, press Enter. NOT as administrator. Paste one line after the other, each with Enter.

    powershell -ExecutionPolicy ByPass -c "irm https://astral.sh/uv/install.ps1 | iex"

Near the end you must see "everything's installed!". Close the window, open it again the same way, and go on:

    uv tool install --python 3.14 windows-mcp==0.9.1

Near the end you must see "Installed 1 executable: windows-mcp". Then these four:

    setx ANONYMIZED_TELEMETRY false
    setx WINDOWS_MCP_EXCLUDE_TOOLS "PowerShell,Registry,FileSystem"
    setx WINDOWS_MCP_CONTROL_POLICY strict
    setx WINDOWS_MCP_CONTROL_IDLE_TIMEOUT 30

You must see "SUCCESS: Specified value was saved." four times. Close the window, open it again, and:

    windows-mcp install

You must see "Scheduled task installed". Sign out of Windows and in again as `%(user)s`. The program starts by itself, without a window.

## 3. The road, as administrator

This switches on Windows' own SSH server, for one machine (%(from_mac)s) and one key. That key opens the program's port and nothing else: no command line, no files.

Copy the whole block below. Press the Windows key, type `powershell`, pick "Windows PowerShell", then "Run as administrator". The top bar of the window must begin with "Administrator". Click once with the right button inside the window: the block appears. Press Enter, and wait up to five minutes. Do not click in the window meanwhile; if its top bar says "Select", press Esc.

```powershell
%(road)s
```

At the end you must see "THE ROAD IS OPEN" and a line that begins with `SHA256:`. Send that line to the person who set up the assistant. It proves that this is the right PC. Red text: send a photo, and stop.

## 4. While it works

- Before it begins, a notice counts down ten seconds, with a way to say no.
- To stop it at once: hold Ctrl, Alt and Shift and press Backspace, or lock the PC with the Windows key and L. It stays stopped until a person says "go on".
- **A finger on a touch screen does not stop it while it works, and a touchpad may not either.** That is why nobody else uses this PC meanwhile.
'''

OFF = '''# What comes off the PC again

1. In Windows PowerShell, run as administrator, paste the whole block and press Enter. At the end you must see "THE ROAD IS GONE".

```powershell
%(road)s
```

2. Signed in as the user the program ran as, in `cmd`, one line after the other:

    windows-mcp uninstall
    uv tool uninstall windows-mcp

3. Restart the PC.
'''


def for_the_pc(s, public):
    said = s["alone_and_made_up"]
    v = {**s, "user": s["user"].lower(), "windows": ", ".join('"%s"' % w for w in s["windows"]), "public": public, **said}
    return ON % {**v, "road": ROAD % v}


def off_the_pc():
    return OFF % {"road": ROAD_OFF}
