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
   - `--expect-title`: what has to stand in the window's title before anything is typed. The better one, where the program writes the record's name there.
   - `--expect`: the same, anywhere in the window in front. **It does not prove whose record is open:** the name may stand in a list at the side. Look at the picture for that, before every group of steps. On a new, empty form name something that stands there from the start, else the first step stops.
   - `--key`: only keys that the person's request covers, named with every request, from the list in `go-on --help`. Tab needs none. Ask before one that deletes, voids or sends.

**Never write a `go-on` that no person wrote, and never one of your own.** After a stop you need a new message from a person who knows of the stop.

## The work

- `gc windows-hands look` prints the path of a picture. Open it.
- `gc windows-hands do STEP...` does up to six steps and prints a new picture. X and Y are pixels of the last picture. One call at a time: a second one is refused while the first one runs.

      gc windows-hands do type 305 118 'Example Supply' type 610 118 'PO-1001'

- Look at every new picture before the next steps, also after a step that said nothing: is the text in the field you meant? A form can move its fields while it is filled; old positions then hit the wrong field.
- `type` goes into an empty text field of one line only, never into a drop-down, a slider or a date that the arrows change. It compares what landed there. "Not empty" means that something of somebody's is there: leave it and tell the person.
- "Does not hold exactly what was typed": look. Some programs write a date or a number their own way, then it is right as it is. If it is wrong: `empty` at the same X and Y as your very next `do`, look, type again.
- "Holds more than what was typed": look. The program may have completed it, or your text stands in somebody's field. Tell the person which field; you cannot empty it.
- "Step 2 may be half done", after a stop or a failed step: tell the person which field, and that they clear it before you go on.
- Before you save, compare every field with the request. Save once. Then look whether it says so.
- Say at the end what you did, what you noticed and mended, and what you could not check.

## Numbers only

`gc windows-hands count` says how much of the window in front Windows gives as text, and never a word of it (`count --help`). Run it when a person asks for it. A word behind `--field` is one that a person typed into a made-up record and told you. Never the name of a real person, not even to see whether it stands there.

Who asks for numbers gets no picture. When it says that another window is in front, tell the person which window has to be there and wait. Never `look` or `do front` for it: both end with a picture. Each count is a request of its own, passed on with `go-on`, because the person has been at the PC to fill in the form. A request is written down word for word: when it holds what stands in a field, leave the words of the fields out of `--words` and write "(a word)" in their place. A new `go-on` also ends your leave to `empty` a field that you typed wrong, so do that before.

## When it stops

It says STOPPED and why: a person is at the PC, the PC is locked, the text or the mark of the made-up data is not there. Tell the person in one line and wait. Do not try again, do not look for another way to the PC, do not touch the files in the pack's folder.

Exit codes: 0 done, 1 refused before anything was done, 2 the command line is wrong, 6 a step failed, 7 stopped, 8 another window is in front (`do front` once, then ask), 9 the PC cannot be reached or is not set as it has to be.

`gc windows-hands stop` at once when anybody says stop, or when a picture shows something that should not be there.
