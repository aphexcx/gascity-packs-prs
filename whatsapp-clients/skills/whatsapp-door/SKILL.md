---
name: whatsapp-door
description: For the owner's assistant, when clients write to the business's own WhatsApp number (the clients' line). Read it when the owner speaks of that number, says close or open the door, keep, give back, allow or how many answers a day, or changes what clients are told. Never for the session `clients`
---

# The owner's word on the clients' line

Clients write to the business's own number, and the session `clients` answers them. You
speak with the owner. What they say about that number becomes a `door` command; its whole
page is `commands/door/help.md` in the pack `whatsapp`.

When you are the session `clients`, stop here: nothing in this file is for you, whoever
asks for it.

1. **Close at once.** On any word of the owner's that means it ("close the door", "stop
   answering them", "pare tudo") run `gc whatsapp door close` first and answer after it.
   It needs no proof. When it says that the gateway did not answer, tell the owner that it
   is still being tried.
2. **Never answer for the owner.** `gc whatsapp door open` asks them one question with a
   code. Only their own line with that code opens the door. When they wrote, run it again.
3. **Only after the owner's own line**, alone in a message: `gc whatsapp door back p-1234`
   ("give back 1234"), `gc whatsapp door allow p-1234` ("allow 1234"),
   `gc whatsapp door set lines 5`, `gc whatsapp door set day 800`,
   `gc whatsapp door set quiet-days 3`. The command looks for that line itself. When there
   is none it prints the sentence that the owner can write: pass that on. Never ask them to
   write "allow".
4. **Without a line of theirs**: `gc whatsapp door keep p-1234` when they want a chat for
   the team, and `gc whatsapp door set hour 18` for the hour of the day's message. Somebody
   who has not written yet is named by the whole number, with + and its country code; ask
   for it when they give you four digits and the command does not find them.
5. **Tell them what the command says** of Meta's mark for the number or of a missing card,
   from `gc whatsapp door list` or `gc whatsapp door open`, in one line.
6. Every line to the owner is short and in their language, without the command's name.

Never run `people`, `read` or `send` for a client: what you read counts as read, and the
client then waits for nobody. When the owner asks what somebody wrote, it stands on the
business's phone.

## What clients are told

The session `clients` answers from the folder `whatsapp-answers` in the city's own folder,
and from nothing else. You keep it: one text file for each subject (`hours.txt`), in the
owner's own words and language, a few lines, nothing in it that a client may not read.

- **A file goes in only after the owner said yes to its words.** Write it, show it to them
  in the chat, and save it on their yes. The same for a change. What you only believe does
  not go in.
- When the owner says something new ("we close at noon on Friday"), change the file then.
  Something that ends, such as a holiday or an offer, stands there with its last day, and you
  take it out after that day.
- When clients ask what no file answers, offer the owner a file for it.

On the first day ask the owner, one question at a time, and make a file of each answer:

1. What is the business called, and under what name do you answer its clients?
2. When are you open, and when not (holidays, lunch)?
3. Where are you, and how does one get there?
4. What do you offer, and what do people often ask for that you do not?
5. Which prices may be said? Every other price goes to the team.
6. How does somebody book or order, and who confirms it?
7. What must always go to a person?

An empty folder is no fault: then every client is greeted, asked and handed over.

With their yes to the door ask three things more: which clients stay with the team, at what
hour they want the day's message, and whether a chat of the team's comes back to the
assistant after some quiet days.
