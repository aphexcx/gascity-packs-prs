Usage: gc windows-hands count [--field WORD]... [--form-empty]

Prints one line of numbers about the window in front, as far as Windows gives it as text: how many elements, how many with a name, with a value, of each kind, how many names occur once, whether one carries the mark of the cursor, whether the look was cut off, how many other open windows are listed above it. No picture is taken. No name, value or title that the look found is printed or written down.

- `--field WORD`, again for each: a word that a person has typed into a text field of a made-up record. The line says in how many elements it stands as the whole name or the whole value, letter by letter, and of which kinds. Take words that stand nowhere else in the window, in two fields at least, with the cursor in one of them.
- `--form-empty`: a person says that the form in front is empty. The line says how many edit fields show a value all the same.

The last word of the line:

- `every-field`: each word stands as the value of an edit field, also of one without the cursor.
- `cursor-only`: the edit field with the cursor shows one of the words, no other edit field shows a value, and another of the words stands in no name and no value of any element. That needs two words.
- `none`: no edit field shows a value, and none of the words stands in a name or a value of any element.
- `unclear`: none of these three is surely true. Read the numbers. When the look was cut off before the end, neither `none` nor `cursor-only` is said. `every-field` can be, because what was seen is there.
- `not-asked`: there was no `--field`.

A dialog is counted together with the window that opened it. `other windows listed above it` is mostly not 0 then, but the program on the PC does not list every dialog: 0 is no proof that there is none. Look at the PC.

Somebody who was at the PC since the last step is a stop. So each count needs a new request (`gc windows-hands go-on`). That request is written down word for word: leave the words of the fields out of it. It also ends the leave to `empty` a field in which the last typing went wrong.

Never a word of a real person: whether it stands there is an answer about them, and the command cannot see whose record is open.

Exit codes: 0 counted, 1 refused, 2 the command line is wrong, 6 not counted, 7 stopped, 8 another window is in front, 9 the PC cannot be reached or is not set as it has to be.

Use --help or -h to display this help.
