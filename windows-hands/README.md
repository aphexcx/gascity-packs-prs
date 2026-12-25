# windows-hands: the careful caller

An assistant can work on a Windows PC through [Windows-MCP](https://github.com/CursorTouch/Windows-MCP), a program on that PC that looks, clicks and types for it. `careful.py` stands between the two, on the assistant's side. It makes the assistant stop when a person wants the PC, and stay stopped.

**This is not a pack yet.** It has no `pack.toml`, `registry.toml` does not list it, and nothing imports it.

## What it does

- It looks at the screen before and after every act. Before and after each of these looks it asks Windows-MCP whether somebody is working at the PC.
- It gives the PC back after every act. While Windows-MCP holds the PC it sees a touchpad and ordinary keys and says nothing of them. Once it has let go, what it saw in the last `idle_timeout_seconds` counts as a person: ten seconds as it comes, 30 with the settings below.
- It notices a person who came and went between two acts. Windows-MCP counts every change of who has the PC, and any change that was not ours is a stop. A PC that was locked in between is one too.
- It stops when the PC is locked, when Windows asks for more rights, when it cannot see the screen, when Windows-MCP reports a person at the PC or gives no clear answer, and when a person says no.
- It says a stop once, in plain words, and gives the desktop back to the person.
- After a stop it calls nothing until a person says "go on", also after a new start. The stop lies in a file.
- Two callers on the same file take turns.
- When a call breaks off, it gives the PC back and passes the error on. If it broke off in the middle of a mouse or keyboard act, the next act is a stop.

## Using it

```python
c = Careful(call, say, stop_file)   # call(tool, args) -> (is_error, text), raises when the line breaks; say(line) tells the assistant
c.go_on("Sam", "fill in the ten orders")   # the person's request, at the start of a job and after a stop
c.act("Click", {"loc": [1800, 900]})
```

**Never give `go_on` to the assistant.** `careful.py` cannot know who calls it. Put it behind a person's message or a button.

**Pass every new request of a person through `go_on`,** not only the first. A person who used the PC since the last act is a stop until then. In the 60 seconds after it the caller waits for the person's hands to leave the PC. Once it has found the PC free, a person at work is a stop.

**One PC, one stop file.** The files beside it (`.last`, `.turn`, `.history`) belong to it. Giving the PC back ends the hold of every program that works through the same Windows-MCP, so nothing else may work there beside this caller. A program that does work there without this caller comes back by itself once nobody has touched the PC for `idle_timeout_seconds`, 30 seconds with the settings below: only this caller stays stopped.

**Set two things on the PC,** and start Windows-MCP anew after it: `WINDOWS_MCP_CONTROL_POLICY=strict` and `WINDOWS_MCP_CONTROL_IDLE_TIMEOUT=30`. Windows-MCP then guards every tool and looks back 30 seconds. That is as long as it holds the PC for one act: after 30 seconds it lets go by itself, whatever the settings. So a touch at the start of a long act should be seen too. In 40 random jobs with Windows-MCP's own code and a stand-in for Windows none was missed; with ten seconds it was nine. Not tried on a PC yet.

The price: an act of more than 30 seconds is a stop without need. And after a `go_on` typed on that same PC the caller starts only when nobody has touched the PC for 30 seconds; if that does not happen within a minute, it stops.

**The person sees a notice.** Before the first call that it guards, and again after each time a person had the PC, Windows-MCP shows a ten-second countdown with a way to say no. That call takes ten seconds longer. In the setting `strict` it is already the first look.

Each act costs two looks and up to six short calls more, in the setting `strict` up to ten.

It runs on Linux and macOS, not on the PC.

## What it cannot do

1. **Stop in the middle of an act for a touchpad or an ordinary key.** The act that is under way ends first. Then comes the stop, and it says that the last step may have landed in the wrong place. Windows-MCP itself breaks an act off only for a mouse moved far enough and for Ctrl, Alt, Shift and Backspace together. Without the two settings above keep the acts short: Windows-MCP then looks back ten seconds, so a touch at the start of a longer act is missed. The ten seconds are its setting `idle_timeout_seconds`; a smaller number there makes this caller miss more.
2. **Promise that a touchpad or a finger counts on every PC.** On the test laptop version 0.9.1 typed on through a touchpad, a finger on the touch screen and an ordinary letter key. With this caller, Windows-MCP's own code turns a pointer movement or a key that Windows reports as a person's into a stop. Whether Windows reports a touchpad and a finger that way has not been seen yet.
3. Hold a stop over a new start when the disk refused the note. The stop's words say so.
4. Be sure of a lock screen in another language. When it covers the whole screen the caller says "probably locked". By its code Windows-MCP also answers "unavailable" while Windows is locked or asks for rights, and that is a stop in any language. It has not been seen on a PC yet.
5. Tell a locked PC from a click on the empty desktop when no window is in front. Both are a stop.
6. Tell a person who has gone again from a fault of Windows-MCP itself. A fault there also changes the count, and that is a stop without need. So does a mouse or keyboard act of more than 30 seconds, after which Windows-MCP lets go of the PC by itself.
7. Notice a person who came between two acts if Windows-MCP was also started anew in that time and its count happens to stand at the same number again.

Windows-MCP guards mouse, keyboard and form tools itself. In its setting `relaxed`, which the test laptop had, it does not guard the others, among them starting a program, setting the clipboard, PowerShell, files, the registry and ending a process (its `tools/control_policy.py`). The caller asks before each of them, whatever the setting.

## Tests

```sh
python3 -m pytest windows-hands/tests -q
python3 -B windows-hands/tests/mutants.py    # by hand, a few minutes
```

`tests/recorded/` holds what Windows-MCP 0.9.1 answered on a test laptop (Windows 10 Pro, English) on 2026-12-25. Taken out for this repository: the time of each answer, and in the UI tree everything below a window except the lock screen's own lines. One program's name in a window title is replaced by an invented one of the same length. `careful.py` reads each one as it read the original.

`mutants.py` plants one fault at a time in a copy of `careful.py`. Each has to turn the tests red.

The caller has seen these answers only in recordings. It has not yet done a job on a real PC.
