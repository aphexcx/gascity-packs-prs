# Self-review, round 1 (gp-en1f)

A fresh reviewer on the lane's own model (Claude Opus 5.5) read the whole diff
START f45e6e5675317d91af2bd6fccf7f0a2018f28f63 to d478877fa924d2d07427da928eb08e5980abf046
against the contract's C7, rule F5 and ruling G6, the two rulings of the ticket
and its STOPS. Verdict: CLEAN, 0 BLOCKER, 0 MAJOR, 3 MINOR, 3 NIT. No STOP holds.

## The two questions

- Q1, can any path make the join's write without a used owner's yes or all five
  conditions of C7? No. The only POST of a membership is PrepareJoinSelf's
  closure, sent only by joinWrite. joinWrite has two callers: the owner's road,
  after the yes is saved as used, the identity is read again and the approver is
  asked again; and joinTeammate, which runs only when teammateDirect holds after
  an INVITED read, refuses --request and --yes, and reads the identity again just
  before the write.
- Q2, can a setting, a mail domain, an environment variable or a flag decide the
  teammate test? No setting, mail domain or address is read; teammateDirect takes
  no configuration. A flag only picks the answer after the test. Two older
  general variables choose which server answers as Google and which state file
  is read; they decide the owner's road's reads the same way, and need the box's
  own user (not STOP 5).

## Findings and outcomes (fixed in ffa5f5b3c3ae9691cd12b8dd404a9eb85d62bd5c unless said)

1. MINOR, ORDINARY, gchat/README.md (help.md alike): "Where any of these is
   false, the chat goes to the owner's code as before" claimed more than is
   proven. FIXED: the README says what is known (if Google does not show such a
   chat INVITED the rule never fires; a failed or domain-less members read, or no
   learned domain id, needs the owner's code); help.md speaks of the other
   conditions only once Google shows the identity invited.
2. MINOR, ORDINARY, ledger/join.go and README: the basis words said "once a
   direct chat met the five conditions", but a --request or --yes there records
   no basis. FIXED: both say the bare form; the README adds that a
   no_code_needed answer carries none.
3. MINOR, FAULT, app/app.go:236-237 and inbound/inbound.go:1274-1276 (code at
   START): the learned domain id is not tied to the account it was learned for.
   If the credential's account and the account Google shows differ and the
   adapter shuts down between that observation and persistIdentity,
   saveShutdownState moves the state's identity without clearing the domain id;
   the join's check that the state names the join's identity then passes with the
   other account's domain id. NOT FIXED HERE: the fix is in how the domain id is
   learned (app.go, inbound.go), which the ticket puts out of scope ("how often
   the mayor's own domain id is learned"); FAULT reach, for the parked ticket.
   The lane confirmed the shutdown save in the code; the sequence was not run.
4. NIT, ORDINARY, join.go: a request sent straight to the route with an empty
   "yes" was taken as the bare form and joined (all five conditions still held;
   the shell refuses an empty --yes). FIXED: decodeJoin records that a yes was
   named; any named yes answers no_code_needed. Test row
   TestJoinTeammateNoCodeTaken/empty_yes; scratch change M22.
5. NIT, ORDINARY, join_answers.go: no_code_needed printed the literal
   "spaces/ID". FIXED: it names the room's id.
6. NIT, ORDINARY, comments: the new U2 to U4 labels reused the names of the
   join's older U1 to U4 (join_answers.go). FIXED: every new mark says
   "UNPROVEN (C7 premise Un)"; the fake's older comment is back to START's words
   with one line beside it.

## The reviewer's runs

The reviewer ran the join tests with -race and the Python join tests in a copy
of the module outside the worktree; they passed. Its go test ./... of the
copy included test/contract with GC_BIN set, which runs the installed gc: it
made a city of its own under a temporary folder with its own HOME, listening on
127.0.0.1 only, and stopped it. The lane's own runs go through the verify
function, which clears GC_BIN, so both real-gc contract tests skip there.
