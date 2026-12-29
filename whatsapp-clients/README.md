# whatsapp-clients

A clients' line for a city that already runs the [whatsapp](../whatsapp) pack: a
business's own WhatsApp number, to which its clients write, beside the Dynasty
number that the owner writes to.

The pack holds one service, one session, two skills, seven doctor rows that say whether
the line is in order (`gc whatsapp status --line clients` prints the same), and no
commands. The service runs the adapter of the `whatsapp` pack beside it, from its own
folder `<city>/.gc/services/whatsapp-clients`, with its own settings and its own
gateway. `gc whatsapp` stays the one command; `--line clients` names this line.

It writes each line into the file of the person who wrote it, in its own folder, and
wakes the session `clients` with a count when somebody waits. No client's words go to
gc.

| File | What it is |
| --- | --- |
| `agents/clients/` | the session: one, started by the wake, a new conversation each time, in a folder of its own, on the account and model that the city gives |
| `template-fragments/whatsapp-clients-v0.template.md` | its rules. A city that writes a prompt of its own for it keeps them with `{{ template "whatsapp-clients-v0" . }}` |
| `skills/whatsapp-clients/` | for that session: the commands, and what to do in each case |
| `skills/whatsapp-door/` | for the owner's assistant: the owner's words about this number, and the answers |

**The answers** lie in `<city>/whatsapp-answers`, one text file for each subject, in the
owner's own words. The owner's assistant keeps them, and a file goes in only after the
owner said yes to it. The session answers from them and hands over the rest; with no file
there it greets, takes the question and hands over.

**`gc whatsapp handover` is not here yet**, and the session needs it: until it is, do not
open a number to it.

`city-fragment.toml` belongs into the city's `include` list.

Import it from the same commit as `whatsapp`. The steps, and what keeps the two
lines apart, are in the whatsapp README under
["A clients' line"](../whatsapp/README.md#a-clients-line). A city that does not
import this pack is not changed by it.
