# windows-hands: an assistant's hands on one Windows PC

An assistant in this city looks at the screen of ONE Windows PC, clicks and types there, and stops when a person wants the PC. It works by picture, so the program on the PC needs no interface of its own.

## The limit of this version

**Only a PC that nobody else uses while the assistant works, and only made-up data.**

- **A finger on a touch screen does not stop it in the middle of a step.** On our test laptop ten taps left no trace while the program held the PC. While it rests, it saw each tap. For a touchpad it is not known yet. So nobody may count on touching the PC to stop it.
- **Whatever it looks at goes to the company that runs the assistant's model.** A picture is the whole screen, with everything that lies beside the agreed window and every notice that pops up. So no real patients, customers or orders, and no program on that PC that has them.

What the commands enforce of it: a picture, a click or a letter only while an agreed window is in front; that window has to hold words that stand there only with the made-up data, else it stops for good, and a window behind it does not count; the PC is reached only inside the office's own network. What they cannot see: whether somebody else uses the PC at other times, and whether the program really has no way to real data. A person says that at the set-up, and it is written down.

## What is on which side

- **On the PC:** [Windows-MCP](https://github.com/CursorTouch/Windows-MCP) 0.9.1, a public program, on the PC's own loopback, without its tools for command lines, files and the registry. And Windows' own SSH server, open for one machine and one key.
- **Here:** this pack. macOS or Linux, Python 3.9 or newer, `ssh`. Nothing to install.

The road between them is an SSH tunnel. The secret half of its key is made here and never leaves this machine. On the PC the key opens the program's port and nothing else: no command line, no files, no other port, no way back, no named pipe. Port 22 is shut in the PC's firewall for every other machine before the server is there. The PC proves itself by the print of its key, which the person at the PC reads out once. On this side the tunnel ends in a socket file that only the city's user can open.

## Set-up

A person does it, not the assistant.

```sh
gc windows-hands setup --host 192.168.1.40 --user hands --from-mac 192.168.1.20 \
  --window "Example Orders" --demo "TEST DATA" \
  --who "Sam" --words "nobody else uses this PC, and all of it is made up"
```

It writes `for-the-pc.md`, a sheet with every line that the person at the PC pastes, about an hour with the waiting. At its end that person reads out a line that begins with `SHA256:`.

```sh
gc windows-hands setup --print SHA256:...
```

## Commands

| Command | What it does |
| --- | --- |
| `gc windows-hands setup` | a person sets up the PC, in two parts |
| `gc windows-hands state` | what is set, whether it may work, who has the PC |
| `gc windows-hands go-on` | passes on a person's request, or their go on after a stop |
| `gc windows-hands look` | one picture |
| `gc windows-hands do` | up to six steps, then a picture |
| `gc windows-hands stop` | holds at once, until a person says go on |
| `gc windows-hands end` | closes the road for good, deletes key and pictures, says what comes off the PC |

`--help` on each says the rest. The assistant's rules are in [the skill](skills/windows-hands/SKILL.md).

## How it works carefully

- It looks before and after every act, and asks the program whether a person is at the PC. A person, a locked screen, Windows' question for more rights, a screen it cannot see: it stops, says so once, and does nothing more until a person says go on. The stop lies in a file and outlives a new start.
- `go-on` needs a person's name, their words and the time of their message. A message older than the stop does not lift it. **The command cannot see whether the message exists.** It writes down what it was told (`stopped.json.history`). The time of the stop is this machine's own: when its clock is slow, a message from shortly before the stop can lift it.
- Before it types into a field it proves that the field is empty: selecting all of it copies nothing **and** changes nothing in the picture of that line. A field that holds something is left alone, also one that lets nobody copy, like a password box. After typing it copies the whole line and compares letter by letter. Only the very next `do` can empty what went wrong, and only when no more stands there than was typed. On the test laptop 695.09 typed over itself became 695.009, and a capital I looks like a small l; no picture shows either for certain.
- A request can name texts that have to stand there before anything is typed: in the title of the window in front (`--expect-title`), or anywhere in that window, as far as Windows can read it (`--expect`). **The second is no proof of whose record is open:** the same name in a search list or a schedule counts too. It can also name the keys that may be pressed, from a short list. Without that, only Tab and Shift+Tab work: arrows, Home and End change a drop-down or a date.
- After six steps at most, the eyes look again. A form can move its fields while it is filled.

`careful.py` holds the first two, `tool.py` the rest. The program on the PC is set to `strict` and 30 seconds, and nothing works while it is set otherwise.

**Whose eyes.** Everything of the screen, pictures and words, leaves through `eyes.py` and nowhere else. Today it hands them to the assistant. A model on a machine in the building would take the place of that file. That alone would not be enough: the last 20 pictures, the words of a stop (they can hold a window's title) and the letters of a wrong typing also lie in this pack's folder, which belongs to the user the assistant runs as. Nothing but the skill keeps the assistant from opening them, or the road, by itself.

## What it cannot do

1. Stop inside an act for a finger, a touchpad or an ordinary key. The act ends first, a click or a whole text. The program itself breaks an act off for a mouse moved far enough, and for Ctrl, Alt, Shift and Backspace together.
2. Know what a button does before it presses it. `click` goes to a point in an agreed window. A click beside the window can land in another one, and so can any act when a window comes to the front in the second between the look and the act. The next step then stops and says so.
3. Hold a form still. Between the proof that a field is empty and the typing lie about ten seconds, and the typing clicks again. If the form moves by itself just then, the text lands in another field. Where something stood already, the compare finds it, and a person takes it out. Where nothing stood, only the picture after the steps shows it.
4. Type into anything but a text field. Its first key is Home, and that changes a drop-down, a slider or a date.
5. Work in a field of several lines. It looks at one line only: on a blank line between others it takes the field for empty. In a field that cannot be copied it says that nobody has compared it.
6. See a text that has to stand there when Windows cannot read it and only the picture shows it. Then it stops. It also stops when two windows have the same title: nobody can say then which of them is in front.
7. Drag files. A person puts them in place.
8. Be sure of a lock screen in another language. It says "probably locked", and stops.
9. Tell a person who has gone again from a fault of the program. Both are a stop.
10. Leave the PC quite alone while it is stopped. `state` and `go-on` ask the program there who has the PC; they look at nothing and press nothing.

It is slow. A typed field takes thirteen acts, about 25 seconds by our reckoning. Neither that nor the proof of an empty field by its picture has been tried on a PC yet.

## Tests

```sh
python3 -m pytest windows-hands/tests -q
python3 -B windows-hands/tests/mutants.py    # by hand, about half an hour
```

`tests/recorded/` holds what Windows-MCP 0.9.1 answered on a test laptop (Windows 10 Pro, English) on 2026-12-25. Taken out for this repository: the time of each answer, and in the UI tree everything below a window except the lock screen's own lines. One program's name in a window title is replaced by an invented one of the same length. `tests/fake_pc.py` stands in for the PC, `tests/test_road.py` runs a real SSH server with the sheet's own settings. The two blocks of the sheets ran on a throwaway Windows Server 2025 on 2026-12-25: one door opened; another port, a command, files, another key, another user, a door back, a named pipe and a socket file back were refused; a block with a mistake in it left the old settings standing; the second block took everything off, also when it ran twice. On the same Windows without the server the first block fetched it in 17 minutes, started it and printed its line; port 22 was shut for others all that time. `mutants.py` plants one fault at a time; each has to turn the tests red.
