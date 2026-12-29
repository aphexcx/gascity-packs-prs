# whatsapp-clients

A clients' line for a city that already runs the [whatsapp](../whatsapp) pack: a
business's own WhatsApp number, to which its clients write, beside the Dynasty
number that the owner writes to.

The pack holds one service, seven doctor rows that say whether the line is in order
(`gc whatsapp status --line clients` prints the same), and no commands. The service runs the adapter of the
`whatsapp` pack beside it, from its own folder
`<city>/.gc/services/whatsapp-clients`, with its own settings and its own
gateway. `gc whatsapp` stays the one command; `--line clients` names this line.

It writes each line into the file of the person who wrote it, in its own folder, and
wakes the session `clients` with a count when somebody waits. No client's words go to
gc. `gc whatsapp people`, `read`, `send`, `send-file` and `react --chat` read and answer
them, `gc whatsapp handover` gives a chat to the office, `gc whatsapp door` is the owner's
yes, and `gc whatsapp day` their one line a day. **That session itself is not here yet:
until it is, do not open a number to it.**

`city-fragment.toml` belongs into the city's `include` list.

Import it from the same commit as `whatsapp`. The steps, and what keeps the two
lines apart, are in the whatsapp README under
["A clients' line"](../whatsapp/README.md#a-clients-line). A city that does not
import this pack is not changed by it.
