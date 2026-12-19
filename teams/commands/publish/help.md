Usage: gc teams publish --conversation-id <chatId> (--body TEXT | --body-file PATH) [--idempotency-key KEY]

Use a known chat id for a new message. To answer a turn use `gc teams reply-current`.
Send plain text. Reuse the printed key for the same message if the command loses its answer.
