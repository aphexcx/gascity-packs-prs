# gc whatsapp handover

```
gc whatsapp handover p-1234 --lang pt --matter - [--no-answer] [--urgent] <<'END_OF_WORDS'
quer remarcar a consulta de quinta
END_OF_WORDS
gc whatsapp handover team --linked /path/to/wa.py [--line NAME] --group KEY
gc whatsapp handover team off
gc whatsapp handover hours "Mon-Fri 08:00-18:00" | all-day
```

For the clients' line (the pack `whatsapp-clients`): a person of the office goes on
with this chat. Use it when they ask for a person, when no approved answer fits
(`--no-answer`), when they send a voice note, a picture or a file, for a matter on
your owner's own list, and when WhatsApp refuses your answer to them.

- `--lang` is the language in which they write: `en`, `pt` or `es`. They read one fixed
  line in it: somebody of the team answers them here. It promises no time. Write
  nothing of your own beside it, before or after.
- `--matter -`: on standard input one line for the team on what they want, and never a
  file. 160 characters at most, in your
  owner's language and in your own words: `quer remarcar a consulta de quinta`. No name
  and no number. A link, and a number of seven digits or more, is taken out;
  a day and an hour stay. Put a comma between two numbers: `31/12, 12 people`.
- `--no-answer` puts that line into the owner's line of the day, among the questions
  that had no answer ready.
- `--urgent` is for somebody who is in danger, and for nothing else. The team reads it at
  once, in a message of its own that waits for no other. Not for a client who is in a
  hurry or angry. When the chat is the office's already, run it all the same.

What happens then: the chat is the office's, as after a line that somebody there typed.
Nothing more is read or sent there until your owner gives it back, and their last
message stays unread on the business's phone, unless you sent them something before. An
answer that was tried and refused may have marked the chat as read too. In such a chat the
notice alone says that somebody waits. Where
the rules let no line go out (three lines of yours stand after theirs, the day's figure
is spent, their last line is a day old), the chat goes over without it, and the command
says so.

The team hears of it in its own WhatsApp group, through your own number: the last four
digits and your line. One notice for all who wait, five minutes apart at least. Without
such a group your owner hears of it in their own chat with you; on the Dynasty number
that notice has the digits alone. When a notice did not go out, the next hand-over says
so, it is tried again, and after half an hour your owner's assistant is told, after five
minutes for an urgent one. The hand-over stands without it.

| Exit | |
| --- | --- |
| 0 | the chat is the office's |
| 2 | it cannot be asked so |
| 3 | the gateway did not answer. The line says whether the chat stays yours for now, or is on its way: then send nothing there |
| 4 | the chat stays as it was, and the line says why: they wrote something you have not read, they said stop, the office has it already, the door is closed |
| 5 | `UNSURE`: no answer came. Run the same command again in a minute: it says how the chat stands, and nothing goes twice |

At the set-up, once, and never by the session `clients`, which is refused here:

- **`team`** names the group: the whole path of the linked road's `wa.py` (never in a
  folder into which a session writes, or a temporary one), and the name
  under which your owner allowed the group there (`wa.py allow-group`). `--line` names
  one of two linked numbers, where the box has two. The command sets all of it anew:
  without `--line` the line that stood there is gone. `gc whatsapp day` says what stands.
- **`hours`** are the owner's hours for one more line into the same place: "3 people have
  waited more than 15 minutes for an answer". It goes out without you, for the case that
  nobody answers, at most once an hour, and only over your own number. All day until your
  owner names some. `gc whatsapp day tz` sets the time zone.
