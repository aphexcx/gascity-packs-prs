Usage: gc teams reply-current --to <item> (--body TEXT | --body-file PATH) [--idempotency-key KEY]

Use the `teams:<chatId>/<messageId>` item from the turn. Chat replies have no thread or quote.
Send plain text. Reuse the printed key for the same message if the command loses its answer.
