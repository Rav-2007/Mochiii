# Bringing back a session that was cut off

Approved by the owner on 2026-12-30. For the terminal only; VS Code is unchanged.

## What you see

Each launch still opens a fresh chat. When the last session in this project was cut off, one line is on top of it:

```text
↻ Your last session here was cut off 5m ago · 12 questions · last: "fix the login test"
  /resume last brings it back
```

`/resume last` shows that chat, and the next question goes on from it. It is the same session, not a copy: `/save` updates the same saved chat, and `/rewind` and `/undo` still reach the edits reviewed before the cut.

## The rules

1. **Cut off is any ending you did not choose:** a crash, `kill -9`, power lost, a reboot, a closed window, a dropped SSH connection. Leaving with ctrl+c or `/exit` is choosing, and leaves nothing to bring back. This replaces the rule of 2026-11-14 that a window closed without saving is erased by the next launch.
2. **A line, not a question.** It calls no model, costs nothing and never takes a keystroke.
3. **Told once per cut.** `/resume last` goes on working after the line is gone, for seven days. After that the daemon sweeps the chat (`daemon/chatwindow.go`).
4. **The newest one.** When several were cut off, a reboot with three windows open, the line and `/resume last` both mean the newest. Once it is back, the next launch tells about the next.
5. **Nothing is sent to the model by coming back.** A question that was cut off is not asked again.
6. **A chat on screen that is not saved is asked about first**, as `/resume <n>` does. With nothing cut off, `last` is a saved chat's name like any other.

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

## Where it lives

| Part | File |
|---|---|
| The record and its lock, for both halves | `protocol/windowrecord.go`, `protocol/windowlock_unix.go`, `protocol/windowlock_windows.go` |
| The capability, the offer and the request | `protocol/sessionoffer.go`, `protocol/extras.go` |
| Finding the newest cut-off session; the sweep | `daemon/sessionoffer.go`, `daemon/chatwindow.go` |
| The line and `/resume last` | `clients/tui/sessionresume.go` |

## Not built

- **Asking a cut-off question again by itself.** It could repeat a command, or spend money, unasked.
- **Background servers the session had started.** They stop with the app that started them.
- **VS Code.** Its windows share one chat, which it reloads itself.
