Usage: gc gchat upload [--account NAME] --file PATH [--to MESSAGE] [--top-level] [--session ID] [--conversation-id spaces/ID] [--thread spaces/ID/threads/ID] [--body TEXT | --body-file PATH] [--idempotency-key KEY]
Answer with the command printed by the turn: reply-current requires --to MESSAGE.
Find MESSAGE on its Message id line or in the gchat: item of its first line.
The adapter takes the space and thread from the message. Edit, deletion and reaction ids also work.
publish and upload require --to or --conversation-id; both must agree. An additional --thread must agree too.
publish with a space starts a new topic and answers nothing. --top-level sends without a thread.
The result names conversation_id, space_name when known, thread and in_reply_to.

Use --help or -h to display this help.

The last line on stderr and the exit code say the outcome:
0 delivered and recorded; 3 delivered, not recorded: never send it again;
1 not delivered: safe to send again; 4 unknown: look in the room first.
A send may take 5 minutes when gc is slow; let the command run that long.

Keep the printed idempotency key and pass --idempotency-key KEY when retrying. --body-file preserves newlines. Upload requires an absolute file path within the configured upload root.
Standard ZIP-based Word (.docx), Excel (.xlsx), and PowerPoint (.pptx) files keep their Office content type. For non-ZIP files with these extensions, including password-encrypted Office documents, the content type is detected from the file contents.

Uploads allow one second per 256 KiB plus command overhead. The server budgets
against the configured maximum (up to Chat's 200 MiB cap); the command budgets
against the file size and adds 20 seconds for the proxy response.

In a city with two Google Chat accounts --account NAME picks one; see "A second account" in the pack's README.
