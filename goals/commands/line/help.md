Usage: gc goals line --goal NUMBER [--now FIGURE]

Writes this week's line on one of the owner's goals. The line comes on standard
input: one line, at most 300 characters. The owner's page shows it.

--goal NUMBER   the goal's number in the last `gc goals list`
--now FIGURE    today's figure, a plain number such as 1200 or 4.5, only for a
                goal that counts something

It prints "Kept on goal ..." with the goal's words when the site kept the line.
Anything else says why, and whether the line is not kept or may be.
