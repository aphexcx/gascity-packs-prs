# gc whatsapp forget

```
gc whatsapp forget p-1234
gc whatsapp forget --all [--yes]
```

For the clients' line (the pack `whatsapp-clients`), on the owner's word only.
What is kept on this box of the person `p-1234` goes at once: the talk with them,
their number and when they wrote. It cannot be brought back. When they write
again they are somebody new.

`--all` does this for everybody. Without `--yes` it does nothing yet: it says how
many people that are, and the command to run on the owner's yes.

- A stop stands. The list of those who said stop is not touched, so nobody on it
  is written to.
- WhatsApp's own chat on the business's phone is not touched either.
- Without this command a person's talk goes 90 days after their last line.
