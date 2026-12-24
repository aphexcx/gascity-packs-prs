# gc whatsapp inbound show

```
gc whatsapp inbound show
gc whatsapp inbound show <ref>...
```

The messages the adapter has stopped trying to give the assistant. The adapter
mails the assistant once about each, with this command.

Alone it lists them, oldest first, without their text: the ref, the sender,
when the message was sent, whether it `never reached you` or `may have reached
you`, when it was given up and why. With refs it prints each message, the path
of its saved file when it has one, and the reply command.

`never reached you` rests on gc's word that no copy was typed into the session.
After `may have reached you`, look in the conversation before you answer.

It reads `<city>/.gc/whatsapp/inbound_dead_letter/` and changes nothing. It
works while the adapter is down.
