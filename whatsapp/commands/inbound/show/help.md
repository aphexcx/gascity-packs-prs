# gc whatsapp inbound show

```
gc whatsapp inbound show
gc whatsapp inbound show <ref>...
```

The messages the adapter has stopped trying to give the assistant. The adapter
mails the assistant once about each, with this command.

Alone it lists them, oldest first, without their text: the ref, the sender,
when the message was sent, whether it `never reached you` or `may have reached
you`, when it was given up and why. With refs it prints each message, every line
of it after `> `, the path of its saved file when it has one, and the reply
command. A file name that holds a line end or a control sign is printed without
it, with the pattern that opens the file. For a message older than a day it also
says what to do when the reply is refused with `window_closed`. A notice (a
delivery that failed, somebody who joined) has no reply command.

`never reached you` rests on gc's word that no copy was typed into the session.
After `may have reached you`, look in the conversation before you answer.

It reads `<city>/.gc/whatsapp/inbound_dead_letter/`, and of the adapter's env
file the one key `WHATSAPP_MEDIA_DIR`. It changes nothing, and works while the
adapter is down.
