# gc whatsapp status

```
gc whatsapp status [--line clients] [--json]
```

Shows the WhatsApp door's state without secrets, message text or full phone
numbers: whether the city is enrolled (a 401 from the gateway stops polling),
the gateway link (held or poll, state, reason, last wake and reconnect count),
the last poll, the inbound entries in flight by state and the acks owed, the
dead letters and when the newest was given up (`gc whatsapp inbound show` lists
them), every terminal hold by rid (resolve with `gc whatsapp inbound
resolve`), every restore gap by conversation (clear with `gc whatsapp inbound
clear-gap`), and per bound conversation (last four digits) the window's close time and
the window-keeper's state: consent, the day's update raised or not, the marks
fired, the lapses.

Also shows never-silent enabled state, health age or unknown reason, open
outages and their mail sent marks, and the owner-line count for seven days.
Use `--json` for the same adapter status as structured JSON.

`--line clients`, as the first words, asks the clients' line (the pack
`whatsapp-clients`) in place of the Dynasty number. It prints eight lines: whether
the box is enrolled, then what the seven doctor rows of that pack say, in the same
words: the route, the session `clients`, the gateway, the door with its reason, the
gateway's look at Meta, the AI account's no-training mark, and how many wait for how
long. No client's name, number or text is in it. It ends 1 when the line's process
does not answer. `--json` prints that process's own answer, but only the fields that
are known to hold nothing of a client.
