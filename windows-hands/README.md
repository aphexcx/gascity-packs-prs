# windows-hands: the careful caller

An assistant can work on a Windows PC through [Windows-MCP](https://github.com/CursorTouch/Windows-MCP), a program on that PC that looks, clicks and types for it. `careful.py` stands between the two, on the assistant's side. It makes the assistant stop when a person wants the PC, and stay stopped.

**This is not a pack yet.** It has no `pack.toml`, `registry.toml` does not list it, and nothing imports it.

## What it does

- It looks at the screen before and after every act, and asks before every act whether somebody is working at the PC.
- It stops when the PC is locked, when Windows asks for more rights, when it cannot see the screen, when Windows-MCP reports a person at the PC, and when a person says no.
- It says a stop once, in plain words, and gives the desktop back to the person.
- After a stop it calls nothing until a person says "go on", also after a new start. The stop lies in a file.
- Two callers on the same file take turns.

## Using it

```python
c = Careful(call, say, stop_file)   # call(tool, args) -> (is_error, text); say(line) tells the assistant
c.go_on("Sam", "fill in the ten orders")   # the person's request, at the start of a job and after a stop
c.act("Click", {"loc": [1800, 900]})
```

**Never give `go_on` to the assistant.** `careful.py` cannot know who calls it. Put it behind a person's message or a button.

After a `go_on` it waits up to 60 seconds for the person's hands to leave the PC. At any other moment a person at work is a stop. Each act costs two looks and one question more.

It runs on Linux and macOS, not on the PC.

## What it cannot do

1. **Notice a person whom Windows-MCP does not notice.** On the test laptop version 0.9.1 typed on through a touchpad, a finger on the touch screen and an ordinary letter key. The laptop's pointing stick, Ctrl, Alt, Shift and Backspace did stop it.
2. Hold a stop over a new start when the disk refused the note. The stop's words say so.
3. Be sure of a lock screen in another language. When it covers the whole screen the caller says "probably locked". One that is neither named, nor on top, nor blind is not seen.
4. Guard every tool. Before an act only the answer "user" counts as a person at work, so an error or an empty answer lets the act through. Mouse, keyboard and form tools Windows-MCP itself refuses while a person has the PC. The others it does not refuse in its setting `relaxed`, which the test laptop had: among them starting a program, setting the clipboard, PowerShell, files, the registry and ending a process (its `tools/control_policy.py`). Its setting `strict` covers every tool; that is not tried.

Three small faults are known and stay for the next change:

- After a `go_on` that only looks follow, the next person at the PC is waited for, up to 60 seconds, and not a stop at once.
- A failed act whose error happens to quote one of Windows-MCP's words for "a person has it" is said as "Somebody has taken the PC".
- "No window is in front" also comes when somebody has clicked on the empty desktop: a stop without need.

## Tests

```sh
python3 -m pytest windows-hands/tests -q
python3 -B windows-hands/tests/mutants.py    # by hand, about four minutes
```

`tests/recorded/` holds what Windows-MCP 0.9.1 answered on a test laptop (Windows 10 Pro, English) on 2026-12-25. Taken out for this repository: the time of each answer, and in the UI tree everything below a window except the lock screen's own lines. One program's name in a window title is replaced by an invented one of the same length. `careful.py` reads each one as it read the original.

`mutants.py` plants one fault at a time in a copy of `careful.py`. Each has to turn the tests red.

The caller has seen these answers only in recordings. It has not yet done a job on a real PC.
