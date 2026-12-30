# wa-token: a new token for the Dynasty number's gateway

The gateway of the Dynasty number (the Worker `whatsapp-gateway`) speaks to Meta
with one access token. Every customer on that number hangs on it. `wa-token.py`
puts a new one in without a gap and then ends an old one. It changes this one
secret of this one gateway and nothing else at Cloudflare.

**Nobody presses the button "Revoke tokens" at Meta.** It ends every token of the
system user, the one the gateway runs on with it. Meta's call for the end of one
token is what `wa-token.py end` uses
([Revoke Access Token](https://developers.facebook.com/docs/business-management-apis/system-users/install-apps-and-generate-tokens),
read on 2026-12-29).

It runs on the operator's Mac, on no box. It opens keys, so it is run only as an
installed program: the bytes that were reviewed, at one fixed path, with their sum
on the list of installed programs.

## Before the first run

| What | Where | Mode |
|---|---|---|
| `whatsapp/ops/wa-token.py` of the merged commit | the folder of the installed programs | 755 |
| `settings.json`, written once by hand | `~/.config/wa-token/` | 600 |
| the Cloudflare key: Workers Scripts, Edit | `~/.config/citadel-mayor/cloudflare/api-token` | 600 |
| the secret of our app at Meta (App settings, Basic) | `~/.config/citadel-mayor/whatsapp/META_APP_SECRET` | 600 |
| the old token, when we hold it | `~/.config/citadel-mayor/whatsapp/META_ACCESS_TOKEN...` | 600 |
| the agents' sign-in at the vault | `source ~/.config/infisical-agent/token.sh` in the shell that runs it | |

`settings.json` holds no key. It decides where keys are sent, so its sum goes onto
the list of installed programs beside the program's:

```json
{
  "cloudflare_account": "<the account's id>",
  "vault_project": "<the vault project's id>",
  "vault_environment": "<an environment that is synced to nowhere>",
  "vault_folder": "/whatsapp-token",
  "meta_app_id": "<the id of our app at Meta>",
  "phone_number_id": "<the Dynasty number's id: WhatsApp, API Setup>",
  "dynasty_number": "<the number itself, as a person dials it, with its +>"
}
```

The folder in the vault must exist, and the sign-in must be able to read and write
there. Whoever can read it can send as the Dynasty number.

It needs Python 3.12 or newer, and nothing beside it. The sum is taken from the
merged commit, never from a working copy:

```sh
git -C <clone> show <merged commit>:whatsapp/ops/wa-token.py | shasum -a 256
```

`python3 -I wa-token.py --help` opens no key and calls nobody.

## The sitting

All of it in one sitting, with somebody signed in at Meta to its end: if anything
goes wrong at step 4, a new token is one minute away.

1. **At Meta**: Business settings, System users, the system user of the gateway,
   Generate token. Our app; expiration **Never**; `whatsapp_business_messaging`,
   `whatsapp_business_management`, `business_management`. A token that ends is
   refused, because the gateway renews none, and so is one that lacks any of the
   three: with the third one missing, the end of the old one could fail later.
2. **`wa-token.py set --way-back NAME`**. NAME is the old token: the name of its key
   file, or of its copy in the vault. The program looks at Meta whether it lives and
   reaches the number, and only then asks for the new one at a hidden prompt. If
   nobody holds an old one that lives, there is no way back: `set --no-way-back`
   says so first. Either way it keeps a copy of the new one in the vault and shows
   its name, `GATEWAY_TOKEN_` with the day and the time.
3. **The test.** Wait one minute, then write to the Dynasty number from a phone that
   is connected to it. The answer is the only proof: nobody can read a token back out
   of the gateway, and for some seconds the version before may still answer.
   No answer in five minutes:
   - with a way back, `wa-token.py set --held NAME`, NAME being the old token again.
     For a key file it does not need the vault. Then the test once more. From here on
     the old token is the live one, and the new one is the one to end;
   - without one, make another token at Meta and run `set --no-way-back` again.
4. **`wa-token.py end NAME`**, once the answer came. Which one it is depends on the
   way that led here:

   | The way | The gateway runs on | `end` takes |
   |---|---|---|
   | `set --way-back OLD`, and an answer | the new token, `GATEWAY_TOKEN_...` | OLD |
   | the same without an answer, then `set --held OLD`, and an answer | OLD | the `GATEWAY_TOKEN_...` of the new one that failed |
   | `set --no-way-back`, and an answer | the new token, `GATEWAY_TOKEN_...` | nothing, or a `GATEWAY_TOKEN_...` that failed before it. The token from before is held by nobody, so this program cannot end it: it lives on |

   It shows which token it is about to end and which one the gateway runs on, and
   wants the words typed. It cannot be taken back. Then it looks at Meta whether the
   live one is well and the other one is dead. A second one is ended by a second
   `end`.

| It stops with | What stands | What to do |
|---|---|---|
| any `STOP` of `set` before "The new token is good", or of `set --held` before "lives and reaches" | the gateway has the token it had. A new token that was refused lives on at Meta | what the line says |
| "A copy of the new token may lie in the vault as GATEWAY_TOKEN_..." | the gateway has the token it had. The vault took the copy, or it did not: its answer was lost | the same `set` again with the same token. A copy that is there is used, and no second one is made. When nobody has that token at hand any more, for Meta shows it once: `set --held` with the name in the line, which also says when no copy is there. When that token is not wanted any more, the copy is what ends it: `end` takes its name, once another token was set |
| "It is not sure which token the gateway has now" | Cloudflare refused the call or gave no clear answer. Every token lives, and none can be ended | one of the commands under the line. Should "Once more" stop with "shows no new version" each time: `set --held` with the old token, then `set --held` with the new one |
| "an older version of the gateway answers than the newest" | nothing was set. Somebody rolled the gateway back, or uploaded a version without deploying it | the paragraph "If it was rolled back all the same" |
| "The gateway got another version" | nothing was ended. Something was deployed or rolled back since `set`, perhaps while `end` waited for the word, and a rollback brings an old token back | after a rollback, or when nobody knows, first `wrangler deploy` of the commit that should run: before that Cloudflare refuses the next step. Then `set --held` with the token that belongs there, the test again, and `end` |
| "NAME still lives" | that one was not ended, the live one is well | `end NAME` again. When Meta refuses it each time, the live token may lack `business_management`: `set` a new one, for which the program asks for it, and end both old ones after the test |
| "It is not known here whether NAME is dead now" | Meta was asked to end it, and then could not be asked what became of it. When the line says so, the live one was looked at and is well | the command under the line |
| "it is not known here whether that token lives" | Meta could not be reached. When nothing is said of "nothing was ended", the old one may be dead or not | write to the number; then the last command under the line says what became of the old one |
| "MAY BE SILENT NOW" | the token the gateway runs on no longer answers as it should | write to the number at once; no answer: one of the commands under the line |

**No `wrangler rollback` across a change of the token.** Cloudflare keeps a secret
with the version it was set in, so a rollback to a version from before the `set`
brings the old token back; after `end` that one is dead and the number is silent.
Look before the command: `wrangler versions list` shows each change of a secret as
"Secret Change", for the ten newest versions. When one is newer than the version you
want, or that version is not on the list, do not roll back: deploy the older commit
with `wrangler deploy`, which never deletes a secret.
Wrangler's own question ("The following secrets have changed") is no safeguard: in a
shell without a terminal, an agent's for example, it answers itself with yes.

If it was rolled back all the same, `set` cannot help at once: Cloudflare changes no
secret while an older version answers than the newest. First `wrangler deploy` of the
commit that should run, then `wa-token.py set --held NAME` with the token that lives.
(Read in Cloudflare's pages and in wrangler 4.154 on 2026-12-29, not tried.)

**Whatever else uses the old token stops with it**, calls that are made by hand
with it too. They take the new one from its copy in the vault.

`~/.config/wa-token/state.json` remembers which token was set last, by its name and
a salted sum, and which version of the gateway that made. No key is in it.

No copy in the vault is ever written over or deleted, because only a token that we
hold can be ended alone. The copy or the key file of a dead token is of no use and
can go.
