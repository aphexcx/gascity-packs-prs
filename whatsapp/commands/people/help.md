# gc whatsapp people

```
gc whatsapp people
```

For the clients' line (the pack `whatsapp-clients`): who wrote to the business's own
number and waits for an answer, whoever waits longest first. It opens nothing.

```
p-1234: 2 unread, waits 6 minutes
p-5678: read, and not answered yet
1 chat(s) with something new are the office's, and nothing is read or sent there until ...: p-9012
done 1 people wait; nothing was opened. Next: gc whatsapp read --chat p-1234
```

- `p-` and the last four digits of their number is what a person is called here; two
  who end alike get more digits, and each is read once more under the new name before an
  answer goes out. When WhatsApp gives no number, four signs of WhatsApp's own id stand in
  their place.
- Only who wrote in the last 24 hours is listed: nobody is answered later than that.
  Whoever said stop is not listed. Whoever cannot be answered now is, with the reason.
- Exit 2: the door of this number is not open (with nobody from the last 24 hours it
  says that nobody waits). Exit 3: its gateway did not answer.
