# gateway-deploy: deploy our Teams gateway from main

`gateway-deploy.py` puts the gateway that main has onto Cloudflare, looks at it for a
minute, and goes back by itself when the look is bad. Nobody types `wrangler` for it.

It takes the gateway's name and nothing else, but for one word that says what to do: no
path, no commit, no address, no key and no option. The list of names is closed, and
`teams` is the only one on it.

It runs on the operator's Mac, on no box. It opens a key, so it is run only as an
installed program: the bytes that were reviewed, at one fixed path, with their sum on the
list of installed programs. A copy in a clone of this repository is never run. Below,
`gateway-deploy.py` stands for the installed one with its whole path.

## Before the first run

| What | Where | Mode |
|---|---|---|
| `teams/ops/gateway-deploy.py` of the merged commit | the folder of the installed programs | 755 |
| `settings.json`, written once by hand | `~/.config/gateway-deploy/` | 600 |
| the Cloudflare key: Workers Scripts, Edit, and the zone of the gateway's address | `~/.config/citadel-mayor/cloudflare/api-token` | 600 |

`settings.json` holds no key. It names the tool that gets one, so its sum goes onto the
list of installed programs beside the program's:

```json
{
  "account": "<the account's id at Cloudflare>",
  "python": "<full path of Python 3.12 or newer: the program does its work in this one>",
  "node": "<full path of Node 24, the file itself and no link>",
  "packages": "<full path of a node_modules folder that was installed from teams/gateway/pnpm-lock.yaml>",
  "tool_sum": "<the sum of these two, see below>",
  "teams": {
    "database_id": "<the id of the gateway's D1 database>",
    "first_version": "<the id of the version that is live before the first run; empty at first>",
    "first_commit": "<the commit of main that this version was built from, in full>",
    "looked_at": "<empty, or a commit of main in full: see below>"
  }
}
```

- **The tool's sum.** Node and wrangler get the key, so the program looks at every file of
  them first: another sum, and nothing starts. Leave `tool_sum` empty at first. The plan then
  stops and names the sum that it found. Take it into the settings only when you installed the
  packages yourself, from the lock file of main.
- **The first version.** A version that this program brought carries its commit as a tag at
  Cloudflare. The one from before has none, so the settings name its id and its commit. Leave
  `first_version` empty at first. The plan then stops and names the id and the day of the
  version that is live. When that is the day of the last deploy by hand, the id goes into the
  settings. Any other version without a tag is unknown to the program, and it deploys nothing
  over it.
- **`looked_at`.** When the plan stops at "A person looks first at", that person does what is to
  be done, applies a migration for example or installs the packages anew. Then `looked_at` gets
  the commit of main up to which that is done, and the program goes on. It does not help with a
  change of what the Worker is bound to in `wrangler.toml`, a value under `[vars]` too: the look
  after the deploy would find other bindings and go back, and across a new object class
  Cloudflare does not go back at all. A person deploys that one, by `teams/gateway/README.md`.

It needs git beside it. Whichever Python starts it (3.9 or newer), the work is done by the one
that the settings name, started anew with an empty environment. The program checks that it
runs in that very one. The program's sum is taken from the merged commit,
never from a working copy:

```sh
git -C <clone> show <merged commit>:teams/ops/gateway-deploy.py | shasum -a 256
```

## The run

1. **`gateway-deploy.py teams`** prints the plan. It opens the key, asks Cloudflare which
   version is live, fetches main from GitHub, and builds main's gateway without the key. It
   changes nothing. It says what is live, what main has, what would change, by title, and
   what stands in the way.
2. **`gateway-deploy.py teams live`** does it, once. It makes the same looks again first.
   What was built without the key goes up as it is, and takes over at once. The boxes' open connections break
   and come back by themselves within about half a minute, and no message is lost.
   There is one other case. When the look after the last deploy never came to a good end, the
   run makes that look up and uploads nothing. It says so, and main's newer code needs another
   `live`.
3. **`gateway-deploy.py teams back`** goes back to the version that was live before the last
   deploy of this program. It asks GitHub nothing. A deploy whose upload never came does not
   count: then it goes back from the deploy before that one. The plan says first what is live.

**What is deployed** is the head of main as GitHub has it, fetched anew in each run. Nothing
that lies on this Mac is ever deployed. The gateway's own tests run in no hosted check, so
they are run before the merge.

The one file goes up without its source map. So a fault in the log of the live gateway names a
line of the built file. To find it in the code, build the same commit in `teams/gateway`, with the
packages of its lock file: `wrangler deploy --dry-run --outdir built` gives the same file, and
its map beside it.

**The look before and after.** For a minute after the change, every few seconds: Cloudflare
names the new version, bound to the same database, objects, values and secrets as the one
before. The gateway says that it is well. Its last notification is not older than before,
which another database would show. A caller without a key is refused as before. How the
gateway answered before the deploy stands in the log, and each later look is held against
that, the look after a `back` too. After a way back the first good look is waited for, up to a
minute, because Cloudflare takes its time to bring a version everywhere. Three bad
looks in a row are a bad look, and so are more bad ones than good ones. Then it goes back.

It does not see everything. Whether a message reaches an assistant, a person sees: one line
written in Teams on a box of our own.

## What it says, and what comes next

A run that ends in a `STOP` says what stopped it, what stands `NOW`, and, when there is one,
the `NEXT` command. Each live run stands in the log.

| The words | What stands | What to do |
|---|---|---|
| `DONE` | the new version is live, and it was well for a minute. "Not all the time" names bad looks in between | one line in Teams on a box of our own |
| "NOTHING TO DO" | the code that is live is main's | nothing |
| "the last look after this very code was bad" | the code that is live is main's, and it was not well after its deploy | `back`, when the plan names it. When that is refused, a person goes back at Cloudflare's own page, Deployments. "Another hand made this version live": a person looks whether it is well |
| "which this program does not write" | the log has a line of an older form of this program, or of another hand. No key was opened | a person looks at Cloudflare which version should be live, and puts the log aside. After that `back` knows of no deploy |
| "Nothing was changed" | everything is as it was | what the line before it says |
| "A person looks first at" | the same. Main has more than new code since the live version: other settings, other packages or another form of the database | the lines name the files. A person does that step first, a migration for example. Then `looked_at` in the settings, above |
| "it is not known which commit is live" ... "has no tag of this program" | the same. Before the first run: the settings do not name the first version yet. Later: somebody deployed, or changed a secret, by another way | before the first run see "The first version", above. Later look at Cloudflare who did what. Then the settings name that version's id and commit |
| "builds into more than the one file" | the same. This program brings one file | a change of this program comes first |
| "is a script", "did not start anew" | the same; no key was opened. `python` in the settings is not the program itself | the settings |
| "Its sum is" | the same; the tool got no key | find out who changed Node or the packages before you change the settings |
| "the gateway does not" ... before a deploy | the same: the gateway was not well before | look at the gateway first. `back` works all the same |
| "another gateway-deploy is running" | the same | wait for its end |
| "It went back" | the look was bad, and the version from before is live and well | the reason stands there and in the log. The plan says that the look after this code was bad |
| "made the look up and uploaded nothing" | the version of the deploy before is live, and it is well | the plan: main may have newer code |
| "The gateway needs a person now" | the look was bad, and the way back did not end well | the plan says what is live. Then Cloudflare's own page, Deployments |
| "somebody else deployed" | another version came in the same minute, or "while this run got ready". This run left it alone | the plan |
| "It is not known whether the new version came" | the tool named a fault, or Cloudflare still named the version from before, or gave no answer. An upload can come late | the plan: it holds this run against what is live. When the new version is there, it wants the look made up. When not, `live` again |
| "had no clear end" | the same, said by the next run, with what is live now | what the plan says |
| "was cut off in the middle" | an earlier run was killed. The plan says what is live now | what the plan says |
| "DID NOT COME TO A GOOD END" | the version of the last deploy is live, and nobody has looked at it for long enough. At this one look it is well | `live`: it makes the look up, uploads nothing, and goes back when it is bad |
| "has no good end" ... "the gateway is not well" | the same, and at this one look it is not well. One lost answer can do that | `live`: it looks for the whole time and goes back by itself. `back` goes back at once |
| "was bad, and its version is still live" | the way back was refused or cut off. The reason stands there | `back`. When that is refused again, a person goes back at Cloudflare's own page, Deployments |
| "is not in the log" | a line of the log could not be written. The run went on to its end | keep the line that the screen shows, and look why the log cannot be written |
| "The act had begun" | the run was broken off, or the program has a fault. The new version may be live | the plan |
| "is live already" | there is nothing to go back from | nothing |
| "something else is live" | the version that is live is not from the last deploy of this program | a person looks at Cloudflare first |

**The way back brings no old secret.** Cloudflare keeps the secrets with each version.
When one was changed since, it refuses the way back, and this program does not force it.
The database is never touched, forward or back. So a key of a box that was ended stays ended.

## Where the key is, and for how long

- In the memory of this program, once in a run, and in the header of its calls to
  `https://api.cloudflare.com`.
- In the environment of one child, wrangler, for as long as the upload runs. A program of the
  same user on this Mac could read it there in that time. It is on no command line. The
  gateway is not built there: the build runs before that, in a child without the key, and the one
  file that it made goes up as it is, from a folder of its own, which nobody writes to. Wrangler
  only looks through that file with a helper of its own, to see what form it has. That helper
  is a child of wrangler, so it can have the key too in that time. Its sum is in `tool_sum`.
- What wrangler prints is never shown as it is. The program takes out every part of the key,
  of six signs or more, before it shows or logs a word. Wrangler writes no log file.

`~/.config/gateway-deploy/log` has a line at the beginning and one at the end of each live
run, and one between them when a look was bad: when, the act, the commit, the version from
before (`before=`), the one that came or that a `back` goes to (`after=`), and who called. The
first one also says how the gateway answered before.
