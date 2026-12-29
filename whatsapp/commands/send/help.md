# gc whatsapp send

```
gc whatsapp send - --chat p-1234 [--reply-to ID] [--again] <<'END_OF_WORDS'
Your words.
END_OF_WORDS
```

For the clients' line (the pack `whatsapp-clients`): one message to a person who
wrote to the business's own number. Read first, answer what they asked, and write as one
writes to a person: one short text.

The words come on standard input and in no other way: `-` stands for them, and a file's
name is refused, so that a text cannot be any file of this box. (`send-file` sends files,
from the media folder alone.) Keep
the quotes around the first `END_OF_WORDS`: without them the shell changes the words.

What it asks before anything goes out:

- Is this name still the person whom a read showed you by it? A name is the end of a
  number, and a number can pass to somebody else: then the command says so, and `gc
  whatsapp people` shows who is who.
- Did they write something, or change or delete a line, that no read has shown you? Then
  read first.
- Did they ask who this is, or whether this is a bot? That gets one line of yours, and
  then nothing until they write again.
- Everything else its gateway asks, and its sentence is printed as it stands: is the
  door open, did they say stop, is the chat the office's, is their last line from the
  last 24 hours, how many of your lines stand after it (3), how many answers went out in
  24 hours. **A refusal is final. "The office answered here" ends the matter without a
  word to the client.**

The text: 4096 characters at most, plain. Words between two `*`, `_`, `~` or backticks are
refused, for the phone makes bold and the like of them. `--reply-to ID` quotes the message
with that id, as `read` printed it. The same text to the same person within ten minutes
needs `--again`.

| Exit | The last line |
| --- | --- |
| 0 | `sent 09:31:04Z dest=p-1234` |
| 2, 3, 4 | why nothing went out |
| 5 | `UNSURE`: the answer of the gateway or of WhatsApp did not come. Do what the line says. The same command once more never sends twice |

Each send is written down before it goes out. After a restart in the middle the next
command asks the gateway what became of it. Until that is known no other words go to that
person, and when the first ones did go out after all, `send` says so and asks you to read
first. Only when WhatsApp itself gave no answer can nobody find out: then other words do go
out, and that person may get both.
