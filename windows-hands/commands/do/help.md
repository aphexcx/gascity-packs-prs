Usage: gc windows-hands do STEP...

Up to six steps, in order, then one picture. X and Y are pixels of the last picture.

  click X Y        one left click
  type X Y TEXT    into an empty field, 200 letters at most. A field that holds something, or cannot be seen, is left alone. Then it is copied back and compared, letter by letter
  empty X Y        only in the very next do after a type that went wrong, at the same X and Y, while the field still holds what that left there and no more than was typed; the last step of a call
  key CHORD        tab, shift+tab, and what the request named
  front            brings the first agreed window to the front

type and empty are for text fields of one line. In a field of several lines they look at one line and may type between others; in a drop-down or a slider their first key, Home, changes the value.

One look, do or go-on at a time: a second one is refused with 9 while the first one runs. stop never waits.

Ends with 0 done, 1 refused before anything was done, 2 the command line is wrong, 6 a step failed, 7 stopped, 8 another window is in front, 9 the PC cannot be reached or is not set as it has to be.

Use --help or -h to display this help.
