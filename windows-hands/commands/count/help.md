Usage: gc windows-hands count [--field WORD]... [--form-empty]

Prints one line of numbers about the window in front, as far as Windows gives it as text: how many elements, how many with a name, with a value, of each kind, how many names occur once, whether one carries the mark of the cursor. No picture is taken. No name, value or title is printed or written down.

- `--field WORD`, again for each: a word that a person has typed into a text field of a made-up record. The line says in how many elements it stands as the whole name or the whole value, letter by letter, and of which kinds. Take words that stand nowhere else in the window, in two fields at least, with the cursor in one of them.
- `--form-empty`: a person says that the form in front is empty. The line says how many edit fields show a value all the same.

The last word of the line:

- `every-field`: each word stands as the value of an edit field, also of one without the cursor.
- `cursor-only`: the edit field with the cursor shows one of the words, no other edit field shows a value, and another of the words stands nowhere in what the program on the PC passes on. That needs two words.
- `none`: no edit field shows a value, and none of the words stands anywhere in what the program on the PC passes on.
- `unclear`: none of these three is surely true, or the look was cut off before the end. Read the numbers.
- `not-asked`: there was no `--field`.

Never a word of a real person: whether it stands there is an answer about them, and the command cannot see whose record is open.

Exit codes: 0 counted, 1 refused, 2 the command line is wrong, 6 not counted, 7 stopped, 8 another window is in front, 9 the PC cannot be reached or is not set as it has to be.

Use --help or -h to display this help.
