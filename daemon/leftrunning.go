package main

// A COMMAND THAT STARTS A SERVER IN THE BACKGROUND WORKED, AND WAS SAID TO HAVE
// FAILED (owner, 2026-12-22, "Run the live server": "it isn't even working
// well terminal commands, and fails at every step").
//
// `cd site && nohup python3 -m http.server 8080 > /dev/null 2>&1 &` starts the
// server and returns at once. But the shell puts the whole `cd && nohup ... &`
// list in a background subshell, and that subshell keeps the command's output
// open for as long as the server lives. runShellLine waits runCommandDrain for
// the output to close, then Go gives up with exec.ErrWaitDelay -- which it
// returns only when the shell itself EXITED 0. That was reported as "the
// command could not be run", so the model started the server again, on a port
// the first one already held.
//
// Now it is what it is: exit code 0, and a process left running. Nothing it
// writes after this is read -- the output pipe is closed on our side.
const leftRunningNote = "It left a process running in the background (a server, say), which " +
	"keeps running after this call; nothing more of its output is read. Do not start it again: " +
	"check it with a command (curl, for a server), and stop it with kill when it is no longer wanted."

// localFetchHint follows web_fetch's refusal of a local address. The agent
// that started a server on this machine then asked web_fetch to check it, was
// refused, and said the server worked without having seen it.
//
// Since 2026-12-30 web_fetch does open a server keep_running started
// (pagecheck.go); this is for every other one.
const localFetchHint = ". Only a server you started with run_command's keep_running can be opened here. To check " +
	"another one on this machine, run a command such as " +
	"`curl -sS -i http://localhost:PORT/` with run_command, if it is available; until then, do not " +
	"say the server works"
