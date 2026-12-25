Usage: gc windows-hands setup --host ADDRESS --user NAME --from-mac ADDRESS --window TITLE [--window TITLE] --demo WORDS --who PERSON --words "THEIR WORDS"
       gc windows-hands setup --print SHA256:...

A person decides this, not the assistant. The PC has to be one that nobody else uses while the assistant works, with made-up data only; PERSON says so in THEIR WORDS.

--host and --from-mac are the two addresses in the office's own network, the PC's and this machine's. Other networks are refused.
--user is the ordinary Windows user the program runs as.
--window is how the title of a window begins that may be in front. Name it again for each.
--demo is what can be read in that window only with the made-up data. Without these words in the window in front nothing is touched.
No line breaks or tabs in any of them: they go into the sheet.

The first part writes a sheet for the person at the PC and prints its path. When the sheet is done, that person reads out a line that begins with SHA256: The second part takes it, opens the road and checks the program on the PC.

Use --help or -h to display this help.
