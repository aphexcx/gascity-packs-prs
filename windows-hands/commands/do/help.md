Usage: gc windows-hands do STEP...

Up to six steps, in order, then one picture. X and Y are pixels of the last picture.

  click X Y        one left click
  type X Y TEXT    into an empty field: it is copied before, and a field that holds something is left alone; then copied back and compared, letter by letter; 200 letters at most
  empty X Y        only the field where the last type went wrong, and only while it still holds what that left there; the last step of a call
  key CHORD        tab, shift+tab, arrows, home, end, pageup, pagedown, and what the request named
  front            brings the first agreed window to the front

Only for fields of one line: in a field of several lines it looks at one line and may type between others.

Ends with 0 done, 1 refused before anything was done, 2 the command line is wrong, 6 a step failed, 7 stopped, 8 another window is in front, 9 the PC cannot be reached or is not set as it has to be.

Use --help or -h to display this help.
