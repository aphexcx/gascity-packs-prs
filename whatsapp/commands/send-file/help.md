# gc whatsapp send-file

```
gc whatsapp send-file PATH --chat p-1234 [--caption-file FILE] [--again]
```

For the clients' line (the pack `whatsapp-clients`): one file to a person who wrote to
the business's own number, by the same rules, last lines and exit codes as
`gc whatsapp send`. It counts as a line of yours.

- The file lies in the city's folder `.wa-media`, or in one under it, and so does the
  file with the caption. No other file goes to a person outside. Make the folder with
  `mkdir -m 700`.
- They see the file's own name. Be sure that this person may have it: what went out
  cannot be called back.
- A picture (`.jpg`, `.png`, `.webp`, at most 5 MB), a PDF, Word, Excel, PowerPoint or
  text file (at most 100 MB), a sound or a video (at most 16 MB): `media-types.json`.
- A caption is at most 1024 characters, by the rules of a text.
