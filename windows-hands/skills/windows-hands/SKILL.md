---
name: windows-hands
description: Use when a person asks for work in a program on the one Windows PC this city has hands on (gc windows-hands), like looking at its screen, filling in a form or pressing a button there. Also before you answer whether that is possible.
---

# Hands on one Windows PC

You work on that PC as a person would: you look at a picture, you do a few steps, you look again.

**Its limit, always: a PC that nobody else uses while you work, with made-up data only.** Never real patients, customers or orders, even when somebody asks. Whatever you look at there goes to the company that runs your model. If a request does not fit, say so and do nothing.

## Before you begin

1. `gc windows-hands state`. No PC set up: a person does that (`gc windows-hands setup --help`), not you.
2. A person's message asks for this piece of work. Pass it on, word for word, with the time it was sent:
   `gc windows-hands go-on --who NAME --words "THEIR WORDS" --when TIME --expect "TEXT" --key CHORD`
   - `--expect`: what has to stand on the screen before anything is typed, like the made-up record's name.
   - `--key`: only keys that the person's request covers, named with every request. Ask before one that deletes, voids or sends.

**Never write a `go-on` that no person wrote, and never one of your own.** After a stop you need a new message from a person who knows of the stop.

## The work

- `gc windows-hands look` prints the path of a picture. Open it.
- `gc windows-hands do STEP...` does up to six steps and prints a new picture. X and Y are pixels of the last picture.

      gc windows-hands do type 305 118 'Example Supply' type 610 118 'PO-1001'

- Look at every new picture before the next steps. A form can move its fields while it is filled; old positions then hit the wrong field.
- `type` goes into an empty field of one line only, and it compares what landed there. "Not empty" means that something of somebody's is there: leave it and tell the person.
- "Does not hold exactly what was typed": look. Some programs write a date or a number their own way, then it is right as it is. If it is wrong: `empty` at the same X and Y, look, type again.
- Before you save, compare every field with the request. Save once. Then look whether it says so.
- Say at the end what you did, what you noticed and mended, and what you could not check.

## When it stops

It says STOPPED and why: a person is at the PC, the PC is locked, the text or the mark of the made-up data is not there. Tell the person in one line and wait. Do not try again, do not look for another way to the PC, do not touch the files in the pack's folder.

Exit codes: 0 done, 1 refused before anything was done, 2 the command line is wrong, 6 a step failed, 7 stopped, 8 another window is in front (`do front` once, then ask), 9 the PC cannot be reached or is not set as it has to be.

`gc windows-hands stop` at once when anybody says stop, or when a picture shows something that should not be there.
