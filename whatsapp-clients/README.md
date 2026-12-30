# whatsapp-clients

A clients' line for a city that already runs the [whatsapp](../whatsapp) pack: a
business's own WhatsApp number, to which its clients write, beside the Dynasty
number that the owner writes to.

The pack holds one service and no commands. The service runs the adapter of the
`whatsapp` pack beside it, from its own folder
`<city>/.gc/services/whatsapp-clients`, with its own settings and its own
gateway. `gc whatsapp` stays the one command; `--line clients` names this line.

**This version takes no message and sends none.** It is the ground that the rest
is built on.

Import it from the same commit as `whatsapp`. The steps, and what keeps the two
lines apart, are in the whatsapp README under
["A clients' line"](../whatsapp/README.md#a-clients-line). A city that does not
import this pack is not changed by it.
