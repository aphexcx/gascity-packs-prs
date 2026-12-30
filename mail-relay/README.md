# mail-relay

This pack has a city's own gc run the mail agent, `gc-mail-relay`, as a
service: gc starts it, probes its health and restarts it when it stops. The
agent carries this city's mail to and from other cities through a hosted
relay. Each mail is sealed on the sending machine to the receiving city's
key before it leaves, so the relay holds and passes on sealed mail only and
never sees its text.

The pack is three files. `pack.toml` declares the service, `run.sh` starts
it, and this page says how a city's mayor installs it. The pack holds no
program and no key. You build the program once from source on this machine,
and the program, its settings file and the city's keys stay in the city's
folder.

The examples call this city `alpha` on the relay and `alpha-city` in gc, and
the city it mails `hub`. The relay is at `https://relay.example.com`. Put
your own values in their place.

## What the agent does on this machine

- It runs as the city's own user, under the city's own gc supervisor. No step
  on this page needs an admin password or changes a launchd or systemd file.
- It makes outbound calls only: HTTPS to the relay, and HTTP to the city's own
  API on this machine. It opens no listening network port. The one thing it
  listens on is the Unix socket gc hands it, where gc asks `GET /healthz`.
- It files each mail it receives in the recipient's inbox through the city's
  API, then tells the recipient with the `gc` program.
- It keeps its files in the service's folder, `.gc/services/mail-relay` in the
  city's folder. gc makes that folder when the pack is added.

| In `.gc/services/mail-relay` | What it is | Put there by |
|---|---|---|
| `gc-mail-relay` | the program | you, step 2 |
| `settings.toml` | the program's settings | you, step 3 |
| `peer-keys/<city>.pub` | the signing key of each city this city mails | you, step 3 |
| `secrets/` | this city's encryption keys and their signed statements | keygen, step 4 |
| `place.json`, `seen.json`, `peers/` | how far it has read, what it has filed, each peer's newest key statement | the agent |
| `logs/service.log` | what the agent and its start script print | gc |

## What must already be on the machine

1. gc, with its supervisor running and this city started under it.
2. This city's signing key: the Ed25519 private key file the city signs with
   (PEM, or the key in hex or base64), at mode 0600, and this city's id on
   the relay, the id that key is registered under. Other cities already trust
   this city by that key. The id can differ from the city's name in gc.
3. From the relay's operator: the relay's address, and the signing key of each
   city this city will mail, as one `<city>.pub` file per city, named for
   that city's id on the relay. A `.pub` file is the form gc's
   `trusted_keys_dir` takes: one line of standard base64 for the 32-byte
   Ed25519 public key, with optional `#` comment lines.
4. git, and Go 1.26.6 or newer, to build the program from source.

## Install

Run every block as the city's own user, in the city's folder (the folder with
`city.toml`). Each block sets `SVC` itself, so it can run in a new shell.

**Warning: adding a pack can restart the city's sessions once.** Do step 1
when a restart is fine. If you stop before step 5, take the pack out again
(see "Take it out again"): until the program and its settings are in place,
gc keeps starting the service and it keeps refusing.

### Before step 1: check the tools

```sh
gc supervisor status
go version
git ls-remote https://github.com/aphexcx/gascity.git HEAD
```

Go on when the first line says `Supervisor is running`, `go version` names
go1.26.6 or newer, and `git ls-remote` prints one line. Otherwise fix that
first: the build in step 2 needs all three.

### 1. Add the pack

Import the pack by the repository's address at a reviewed commit of `main`
that has the `mail-relay` folder. Never copy the files into the city: a copy
misses every later fix.

```sh
PACKS_REV=<reviewed-commit-sha>
gc import add https://github.com/aphexcx/gascity-packs-prs/tree/main/mail-relay \
  --name mail-relay --version "sha:$PACKS_REV"
gc import install
gc import list
gc service doctor mail-relay
```

It worked when `gc import list` shows `mail-relay` and the doctor's
`State Root:` line ends in `.gc/services/mail-relay`. The service is not
ready yet, and that is expected: its start script waits for the program and
the settings file. Each time gc starts it, it writes one line to the
service's log. Within a minute,

```sh
SVC="$PWD/.gc/services/mail-relay"
tail -n 1 "$SVC/logs/service.log"
```

prints a line that starts `mail-relay: not starting:` and names the files it
looked for.

### 2. Build the program

Build `gc-mail-relay` from the gc fork's source at the commit named here, and
put it in the service's folder. `GOTOOLCHAIN=local` makes an older Go stop with
an error instead of fetching a newer one. `-buildvcs=true` writes into the
program the commit it was built from and whether any file differed from that
commit, and makes the build stop with an error if it cannot.

```sh
SVC="$PWD/.gc/services/mail-relay"
GC_FORK_REV=895cf97a2d6993e791003dc1cb8f0d16a1130e69
SRC="$(mktemp -d)/gascity"
git clone https://github.com/aphexcx/gascity.git "$SRC" &&
  git -C "$SRC" checkout --detach "$GC_FORK_REV" &&
  (cd "$SRC" && CGO_ENABLED=0 GOTOOLCHAIN=local go build -buildvcs=true -o "$SVC/gc-mail-relay" ./cmd/gc-mail-relay) &&
  go version -m "$SVC/gc-mail-relay" | grep -F "vcs.revision=$GC_FORK_REV" &&
  go version -m "$SVC/gc-mail-relay" | grep -F "vcs.modified=false" &&
  "$SVC/gc-mail-relay" --help
```

It worked when the block prints a `vcs.revision=` line with the commit in
`GC_FORK_REV`, a `vcs.modified=false` line, then the help, which lists the
commands `keygen`, `run` and `send`. The two lines are read from the program in
the service's folder, so they show that program was built from the commit
named here, with no file changed.

The block stops at the first command that fails. When git or go fails, it says
why: the clone could not reach the repository, the clone has no such commit,
or Go is older than 1.26.6. The two checks say nothing when they fail: if the
program was not built from that commit, or a file differed from it, nothing
more prints after the build. Fix the cause and run the block again; it builds
the program again from the start.

Keep the program in the service's folder, never in gc's pack cache: gc
remakes the cache when the pack's pin moves.

### 3. Write the settings file

The settings file is TOML, one key per setting, named as the program names
them. Put the peers' keys in a folder of their own first. The block writes
`settings.toml` only when there is none yet; to change one that is there,
edit it.

```sh
SVC="$PWD/.gc/services/mail-relay"
mkdir -m 700 "$SVC/peer-keys"
cp /path/to/hub.pub "$SVC/peer-keys/hub.pub"
chmod 644 "$SVC/peer-keys/hub.pub"
test ! -e "$SVC/settings.toml" && (umask 077 && cat >> "$SVC/settings.toml" <<EOF
city = "alpha"
relay-url = "https://relay.example.com"
signing-key = "/path/to/alpha-signing.key"
peers-dir = "$SVC/peer-keys"
api-url = "http://127.0.0.1:8372"
gc-city = "alpha-city"
gc = "$(command -v gc)"
encryption-keys-dir = "$SVC/secrets"
state-dir = "$SVC"
EOF
)
cat "$SVC/settings.toml"
```

It worked when `cat` shows full paths where the block says `$SVC` and
`command -v gc`. Key by key:

| Key | What to write | When left out |
|---|---|---|
| `city` | this city's id on the relay, the id its signing key is registered under: 1 to 40 of `a-z`, `0-9` and `-` | refused: required |
| `relay-url` | the relay's address: `https://`, no path | refused: required |
| `signing-key` | the path of this city's signing key file, mode 0600 or stricter | refused: required |
| `peers-dir` | the folder of `<city>.pub` keys; neither it nor a key may be writable by group or others | refused: required |
| `api-url` | the address of the gc supervisor's API on this machine: `http://127.0.0.1:8372`, unless `~/.gc/supervisor.toml` sets another `port` | refused: required |
| `gc-city` | this city's name as `gc cities` lists it | refused: required |
| `gc` | the full path of the `gc` program, since the supervisor's PATH can lack it | `gc` on PATH |
| `encryption-keys-dir` | `$SVC/secrets`, so `keygen` (step 4) and the service use the same folder | under gc, the service's `secrets` folder |
| `state-dir` | `$SVC`, so the commands you run by hand use the service's folder | under gc, the service's folder |
| `socket` | leave it out: gc probes the socket it hands the service | the socket gc hands the service |
| `wait` | leave it out | `25s` |
| `request-limit` | leave it out; it must be longer than `wait` | `35s` |

This install sets no environment variable, and it does not need one. The
start script and the program also read variables, but a service gets no
environment of its own: one would have to be set in the gc supervisor's own
environment, which means a change to its launchd or systemd file outside this
page, and it would then reach every city that supervisor runs. For the record:

- `GC_MAIL_RELAY_BIN` and `GC_MAIL_RELAY_SETTINGS`, each a full path, put the
  program or the settings file somewhere other than the service's folder.
  When one is set, its path is the only place the start script looks.
- `GC_MAIL_RELAY_<KEY>` (the key in capitals, `-` as `_`, so
  `GC_MAIL_RELAY_RELAY_URL`) overrides that key of the settings file.
- The start script always passes the settings file as `--config`, so the
  program's own `GC_MAIL_RELAY_CONFIG` has no effect under this pack.

### 4. Make the encryption key

`keygen` makes this city's encryption key in `$SVC/secrets` and signs its key
statement with the city's signing key. It contacts nobody and never replaces a
key.

```sh
SVC="$PWD/.gc/services/mail-relay"
"$SVC/gc-mail-relay" keygen --config "$SVC/settings.toml"
ls -l "$SVC/secrets"
```

It worked when `keygen` prints the key's id and public key and `ls` shows a
`.key` file at `-rw-------` and a `.statement` file beside it. Run it once:
with a key present it refuses, unless `--rotate` is given, which adds a new key
and keeps the old one.

### 5. Start the service and see it ready

```sh
SVC="$PWD/.gc/services/mail-relay"
gc service restart mail-relay
gc service list
awk '$2 == "start" || $2 == "stop" || !/^[0-9]/ { line = "" } $2 == "published" { line = $0 } END { if (line != "") print line }' "$SVC/logs/service.log"
```

It worked when the `mail-relay` row shows `ready` under both `SERVICE` and
`LOCAL`, and the last command prints a line: the relay has this city's key
statement, so other cities can seal mail to it. The agent says `published`
each time it starts and puts the statement on the relay. The last command
reads only what came after the newest start, so it never shows a `published`
line left from an earlier one. It starts over at each `start` and `stop` line
of the agent, and at each refusal by the start script or the program: a line
with no time in front.

If the row is not ready or no `published` line comes within a minute, the
log's last lines say why. A refusal from the start script names the missing
file. The program names the setting it refused, and `publish-failed` gives
the relay's answer or why it could not be reached.

```sh
SVC="$PWD/.gc/services/mail-relay"
tail -n 5 "$SVC/logs/service.log"
```

### 6. Send one test mail each way

From this city to the mayor of `hub`:

```sh
SVC="$PWD/.gc/services/mail-relay"
"$SVC/gc-mail-relay" send --config "$SVC/settings.toml" hub/mayor \
  --subject "relay test from alpha" --message "one test mail"
```

It prints the mail's id. Ask the mayor of `hub` to check that it arrived, and
to send one back to `alpha/mayor`. The reply shows in `gc mail inbox mayor`
here, and the mayor's session is told of it.

## Take it out again

```sh
gc import remove mail-relay
gc import list
gc service list
```

It worked when neither list shows `mail-relay`. Removing the pack can restart
the city's sessions once, as adding it can.

The service's folder stays, with the program, the settings file and this
city's encryption keys. Leave it if the city may come back to the relay:
adding the pack again finds everything in place. Deleting the folder deletes
the encryption keys, and mail sealed to them can no longer be opened.
