# Bringing back a session that was cut off

Approved by the owner on 2026-12-30. For the terminal only; VS Code is unchanged.

## What you see

Each launch still opens a fresh chat. When the last session in this project was cut off, one line is on top of it:

```text
↻ Your last session here was cut off 5m ago · 12 questions · last: "fix the login test" (not finished) · 2 edits not reviewed
  /resume last brings it back
```

`/resume last` shows that chat, and the next question goes on from it. It is the same session, not a copy: `/save` updates the same saved chat, and `/rewind` and `/undo` still reach the edits reviewed before the cut.

A question that was being answered is there too, marked as interrupted, with the answer up to that point. Edits it had made and you had not reviewed open in the ordinary review. Type `continue` to go on with it.

If only Mochiii's background service dies and your terminal stays open, there is nothing to type: the service is started again, and the same edits open for review.

## The rules

1. **Cut off is any ending you did not choose:** a crash, `kill -9`, power lost, a reboot, a closed window, a dropped SSH connection. Leaving with ctrl+c or `/exit` is choosing, and leaves nothing to bring back. This replaces the rule of 2026-11-14 that a window closed without saving is erased by the next launch.
2. **A line, not a question.** It calls no model, costs nothing and never takes a keystroke.
3. **Told once per cut.** `/resume last` goes on working after the line is gone, for seven days. After that the daemon sweeps the chat (`daemon/chatwindow.go`).
4. **The newest one.** When several were cut off, a reboot with three windows open, the line and `/resume last` both mean the newest. Once it is back, the next launch tells about the next.
5. **Nothing is sent to the model by coming back.** A question that was cut off is not asked again.
6. **No edit is written by coming back.** Each waits for your yes and is checked against the file as it is now: one that no longer fits is refused, and one already made is left out. What auto-approve had written stays written, and `/undo` reaches it.
7. **A chat on screen that is not saved is asked about first**, as `/resume <n>` does. With nothing cut off, `last` is a saved chat's name like any other.

## How it works

Every finished exchange was already stored, under the id of its window (`clients/tui/window.go`). A launch makes a new id, so nothing could reach the old one.

A window now keeps a record of itself while it is open: an empty file, `<state>/windows/<project>/<window>.lock`, with an operating-system lock held on it (`protocol/windowrecord.go`).

| The record | Means |
|---|---|
| none | left on purpose |
| there, and locked | open now |
| there, and not locked | **cut off** |

The system drops the lock with the process, however it ended. A process id would not do: ids are reused, soon after a reboot, and a crashed window would then read as open.

`/resume last` takes the lock on the old window's record and goes on under its id. The lock is what makes two windows asking at once safe: one gets it, the other is told so. If the chat cannot be read after that, the lock is let go and nothing has changed.

Which review belongs to which question was known only to the window that was cut off. It is worked out again from the pins on the backup sessions ([`REWIND.md`](REWIND.md)): a review comes after the exchange it reviews and before the next.

### A question being answered

While a question runs, the daemon keeps two files under `<state>/exchanges/<project>/<window>/` (`daemon/exchangejournal.go`), readable only by you:

| File | Holds | Written | Goes |
|---|---|---|---|
| `<id>.json` | the question (keys removed), the answer so far, the tools used | at the start, at each tool call, and within two seconds of new text | when the answer ends |
| `edits.json` | the edits waiting for review, by exchange | after each tool call that may have changed a file | when the review ends |

The second outlives the first because a terminal can also die with the review open. The terminal says when the review is over.

A file that no running exchange (a question with its answer) owns is what a cut-off one left. One daemon serves a project and knows every exchange it runs, so this is a fact and not a guess. `daemon/exchangesettle.go` puts it in the chat, once, the next time its window asks for anything or a launch looks for a session. The model is told that nobody chose to stop it and that its edits may never have been applied.

**Who stopped it.** A closed connection looks the same whether you pressed esc or your terminal was killed. The window's lock tells them apart: with it free, the turn was interrupted, and its edits are kept.

**Not kept:** unattended runs and runs told to store nothing, the edits of a plan or a check, and more than 16 MB of edits in one turn (the text is kept, and you are told). A long task and a swarm keep their edits in their own ledgers, and come back by their own commands: `/task resume` ([`RESUME_OFFER.md`](RESUME_OFFER.md)) and `/swarm resume` ([`SWARM_DESIGN.md`](SWARM_DESIGN.md#resuming)).

At worst a crash loses the last two seconds of text. In a very large project it can also lose the last edit, because looking for changed files is limited to about a tenth of a turn's time.

## Where it lives

| Part | File |
|---|---|
| The record and its lock, for both halves | `protocol/windowrecord.go`, `protocol/windowlock_unix.go`, `protocol/windowlock_windows.go` |
| The capability, the offer and the request | `protocol/sessionoffer.go`, `protocol/extras.go` |
| Finding the newest cut-off session; the sweep | `daemon/sessionoffer.go`, `daemon/chatwindow.go` |
| A question being answered, kept and settled | `daemon/exchangejournal.go`, `daemon/exchangesettle.go` |
| The line, `/resume last`, and a service that died under an open terminal | `clients/tui/sessionresume.go` |

## Not built

- **Asking a cut-off question again by itself.** It could repeat a command, or spend money, unasked.
- **Going on from the exact word.** Neither a model's reply nor a running command can be continued, only started again.
- **Background servers the session had started.** They stop with the app that started them.
- **VS Code.** Its windows share one chat, which it reloads itself.
