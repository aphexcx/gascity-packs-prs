Usage: gc teams reply-current (--conversation-id <chatId> | --to <item>) (--body TEXT | --body-file PATH) [--idempotency-key KEY]

Copy the line that stands under the message, with its `--conversation-id`, or give `--to` the turn's `teams:<chatId>/<messageId>` item: both answer in that chat. Chat replies have no thread or quote.
Send plain text. Reuse the printed key for the same message if the command loses its answer.
