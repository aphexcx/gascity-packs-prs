# gc line status

The LINE door at a glance.

## Usage

```
gc line status [--json]
```

Shows the time of the last webhook, the count of webhooks taken and of
signatures refused, events in flight, duplicates dropped, dead letters in
and out, whether push is on, held answers and the oldest one's time, the
counts of owners, groups and live invite codes, and never-silent's state.

No secret, no message text and no LINE id is printed.

- **Signatures refused** above zero means something other than LINE posted
  to the webhook address, or the channel secret in the env file is not the
  channel's.
- **No webhook since start** after a person wrote means LINE is not reaching
  the address: check the webhook URL and "Use webhook" in the LINE console.
- **Dead letters** are under `<city>/.gc/line/inbound_dead_letter` and
  `outbound_dead_letter`, one file per conversation, each line whole.
