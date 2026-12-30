# gc whatsapp door

```
gc whatsapp door owner --to CONVERSATION --lang pt
gc whatsapp door owner --linked /path/to/wa.py [--line NAME] --lang pt
gc whatsapp door open | close | list
gc whatsapp door keep | back | stop | allow p-1234
gc whatsapp door set lines 5
gc whatsapp door set day 800 | none
gc whatsapp door set quiet-days 3 | off
gc whatsapp door set hour 18
gc whatsapp door move FILE
```

For the clients' line (the pack `whatsapp-clients`): the owner says whether the
people who write to the business's own number are answered. The session `clients` itself
may use `stop` alone; every other verb refuses it.

- **`owner`** once, at the set-up: where the owner's own chat with you is, and the
  language in which they are asked. `--to` names it on the Dynasty number, as gc
  shows it (`whatsapp/CONVERSATION`); `--linked` is the linked road's tool, when
  they write to you on your own number, and `--line` the name of that line when the
  tool has two on this box. It is changed only while the door is closed.
- **`open`** The first time, after the sign-up sitting, it opens at once: run it on
  your owner's word. Every later time it sends one question with a code into the
  owner's own chat. They say yes by answering with that code alone. When they wrote,
  run `open` again: it looks for that line itself. Never answer for them. A line of
  theirs after the code that begins with "no" or "wait", before the door has opened,
  uses the code up. `open` says so once, and asks them anew only when you run it again
  a minute later. Once the door is open, a "no" to the answering itself means `close`; a
  "no" to another question of yours answers that question and closes nothing. When it can
  be either, ask in one line.
- **`close`** needs no proof. Run it at once on any word that means it, and ask
  afterwards. On the Dynasty number the owner's own "close the door" (or a line with
  nothing but "stop everything" or "pare tudo") closes it by itself, within seconds
  of reaching you. A line of theirs reaches you only after the ones before it.
  When the gateway does not answer, it says so and is tried until it is done: send
  nothing to anybody in between.
- **`list`** prints the state of the door, the figures, who said stop and which chats
  are the office's, by the last four digits.

WHO is `p-1234` as `gc whatsapp people` prints it, or a whole number, one at a time.
Last digits are looked up among all who wrote, whom the office or your owner keeps, and
who said stop. **When they fit two people nobody is touched**, neither by a command nor by
the owner's own line, and the command asks for the whole number, with + and its country
code: `+55 11 98765-0123`. That one is this number and no other. Somebody who has not
written yet is known by it alone. A number with a gap in it, "keep 98765 0123", is one
number and not two people: give it to `keep` as your owner wrote it. When it fits nobody,
ask them for the whole number.

| Command | The owner's own line that it looks for |
| --- | --- |
| `keep WHO` | none. Their "keep 1234" on the Dynasty number does it by itself; run it all the same, for it says when these digits fit nobody, or two people |
| `back WHO` | `give back 1234` |
| `stop WHO` | none. For somebody who asks in other words not to be written to. The name under which `gc whatsapp read` showed them is enough, also when somebody who is known from the stops alone has the same digits. When that name is somebody else's by now, nobody is stopped (nor kept, by `keep`): read first, and then again |
| `allow WHO` | `allow 1234`. Never ask your owner to write it |
| `set lines 5` | `5 lines` |
| `set day 800`, `set day none` | `800 answers a day`, `no limit of answers` |
| `set quiet-days 3`, `set quiet-days off` | `give back after 3 quiet days`, `no quiet days` |

- That line counts only alone in a message, with "please" or a greeting or not, in
  English, Portuguese or Spanish, and only from the last seven days (on the Dynasty
  number: of the newest 200 lines of that chat, yours among them). The newest one
  about the matter wins, by the hour at which it was written, also when it says no.
  A figure is taken back by any newer line with a number, a limit or a no in it ("No,
  keep it at 500 a day"). When there is none, or in doubt, the command prints the
  sentence that your owner can write.
- When somebody changes their number, WhatsApp does not always say whose the new one is.
  Then they are somebody new here: what the owner kept until then goes with them, and a
  `keep` said later about the old chat does not reach them.
- `stop` and `allow` hold on every number of this box, the linked road's too. `allow`
  looks there first: a stop that is newer than your owner's line stays, and is named.
- `set hour` is the hour of the owner's line of the day, 0 to 23.

**`move FILE`** takes the lists that the linked road's tool wrote, once: who said
stop, whose chat is whose, the figure of lines. It opens nothing and brings no yes
along: the sign-up sitting is the first one. It names, by four digits, whom the owner
keeps and who has not written yet. These are NOT kept here, for the list does not say
whether their numbers have the country code, and they are answered like everybody. Tell
the owner so before the door is opened: for each they write `keep` and the whole number,
and you run `keep` with it.

Exit: 0 done; 2 it cannot be asked so; 3 it could not be done; 4 no line of the
owner's says it.
