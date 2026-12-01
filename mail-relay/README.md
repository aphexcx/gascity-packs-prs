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

The examples call this city `alpha` and the city it mails `hub`. The relay
is at `https://relay.example.com`. Put your own values in their place.

## What the agent does on this machine

- It runs as the city's own user, under the city's own gc supervisor. No step
  on this page needs an admin password or writes a launchd or systemd file.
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

1. gc, with this city running under its supervisor. `gc service list`, run in
   the city's folder, answers with a table.
2. This city's signing key: the Ed25519 private key file the city signs with
   (PEM, or the key in hex or base64), at mode 0600, and the id the city is
   registered under on the relay. Other cities already trust this city by
   that key.
3. From the relay's operator: the relay's address, and the signing key of each
   city this city will mail, as one `<city>.pub` file per city (the same form
   gc's `trusted_keys_dir` takes).
4. git, and Go 1.26.6 or newer (`go version`), to build the program from
   source.

## Install

Run every command as the city's own user, in the city's folder (the folder
with `city.toml`), in one shell, so `SVC` keeps its value from step 1 on.

**Warning: adding a pack can restart the city's sessions once.** Do step 1
when a restart is fine.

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
SVC="$PWD/.gc/services/mail-relay"
```

It worked when `gc import list` shows `mail-relay` and
`gc service doctor mail-relay` prints `State Root: .gc/services/mail-relay`.
The service is not ready yet, and that is expected: its start script waits for
the program and the settings file, and says so in one line in the service's
log each time gc tries it.

```sh
tail -n 1 "$SVC/logs/service.log"
```

prints a line that starts `mail-relay: not starting:` and names the files it
looked for.

### 2. Build the program

Build `gc-mail-relay` from the gc fork's source at the commit named here, and
put it in the service's folder. `GOTOOLCHAIN=local` makes an older Go stop with
an error instead of fetching a newer one.

```sh
GC_FORK_REV=895cf97a2d6993e791003dc1cb8f0d16a1130e69
SRC="$(mktemp -d)/gascity"
git clone https://github.com/aphexcx/gascity.git "$SRC"
git -C "$SRC" checkout --detach "$GC_FORK_REV"
(cd "$SRC" && CGO_ENABLED=0 GOTOOLCHAIN=local go build -o "$SVC/gc-mail-relay" ./cmd/gc-mail-relay)
"$SVC/gc-mail-relay" --help
```

It worked when the last command lists the commands `keygen`, `run` and
`send`. Keep the program in the service's folder, never in gc's pack cache:
gc remakes the cache when the pack's pin moves.

### 3. Write the settings file

The settings file is TOML, one key per setting, named as the program names
them. Put the peers' keys in a folder of their own first.

```sh
mkdir -m 700 "$SVC/peer-keys"
cp /path/to/hub.pub "$SVC/peer-keys/hub.pub"
chmod 644 "$SVC/peer-keys/hub.pub"
(umask 077 && cat > "$SVC/settings.toml" <<EOF
city = "alpha"
relay-url = "https://relay.example.com"
signing-key = "/path/to/alpha-signing.key"
peers-dir = "$SVC/peer-keys"
api-url = "http://127.0.0.1:8372"
gc-city = "alpha"
gc = "$(command -v gc)"
encryption-keys-dir = "$SVC/secrets"
state-dir = "$SVC"
EOF
)
cat "$SVC/settings.toml"
```

It worked when `cat` shows full paths where the file says `$SVC` and
`command -v gc` above. Key by key:

| Key | What to write | When left out |
|---|---|---|
| `city` | this city's id on the relay: 1 to 40 of `a-z`, `0-9` and `-` | refused: required |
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

The start script passes the file to the program as `--config`. A
`GC_MAIL_RELAY_<KEY>` variable in the supervisor's environment (the key in
capitals, `-` as `_`, so `GC_MAIL_RELAY_RELAY_URL`) overrides the file's key.

The start script looks for the program and the settings file in the service's
folder. To keep either somewhere else, set `GC_MAIL_RELAY_BIN` or
`GC_MAIL_RELAY_SETTINGS` to its full path in the supervisor's environment;
when set, that path is the only place looked.

### 4. Make the encryption key

`keygen` makes this city's encryption key in `$SVC/secrets` and signs its key
statement with the city's signing key. It contacts nobody and never replaces a
key.

```sh
"$SVC/gc-mail-relay" keygen --config "$SVC/settings.toml"
ls -l "$SVC/secrets"
```

It worked when `keygen` prints the public key and `ls` shows a `.key` file at
`-rw-------` and a `.statement` file beside it. Run it once: with a key
present it refuses, unless `--rotate` is given, which adds a new key and keeps
the old one.

### 5. Start the service and see it ready

```sh
gc service restart mail-relay
gc service list
```

It worked when the `mail-relay` row shows `ready` under both `SERVICE` and
`LOCAL`, and the agent's start line is in its log:

```sh
grep ' start city=alpha ' "$SVC/logs/service.log" | tail -n 1
```

If the row is not ready, the log's last lines say why: a refusal from the
start script names the missing file, and the program names the setting it
refused.

```sh
tail -n 5 "$SVC/logs/service.log"
```

### 6. Send one test mail each way

From this city to the mayor of `hub`:

```sh
"$SVC/gc-mail-relay" send --config "$SVC/settings.toml" hub/mayor \
  --subject "relay test from alpha" --message "one test mail"
```

It prints the mail's id. Ask the mayor of `hub` to check that it arrived, and
to send one back to `alpha/mayor`. Here, the reply shows in `gc mail inbox`,
and the recipient's session is told of it.

## Take it out again

```sh
gc import remove mail-relay
gc import list
```

It worked when `gc import list` no longer shows `mail-relay` and
`gc service list` has no `mail-relay` row. Removing the pack can restart the
city's sessions once, as adding it can.

The service's folder stays, with the program, the settings file and this
city's encryption keys. Leave it if the city may come back to the relay:
adding the pack again finds everything in place. Deleting the folder deletes
the encryption keys, and mail sealed to them can no longer be opened.
