package protocol

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	testWinA = "aaaaaaaaaaaaaaaa"
	testWinB = "bbbbbbbbbbbbbbbb"
)

// holdEnv makes this test binary a window: it opens the record named in the
// variable, says so, and waits to be killed.
const holdEnv = "MOCHIII_TEST_HOLD_WINDOW"

func TestMain(m *testing.M) {
	if dir := os.Getenv(holdEnv); dir != "" {
		if _, err := OpenWindow(dir, testWinA); err != nil {
			os.Stdout.WriteString("failed: " + err.Error() + "\n")
			os.Exit(1)
		}
		os.Stdout.WriteString("held\n")
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// A KILLED WINDOW IS CUT OFF, and one that is running is not: the system drops
// the lock with the process, on every platform this runs on.
//
// Neuter check: skip tryLockFile in holdWindow -- the running window reads as cut off.
func TestAKilledWindowIsCutOff(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "windows")
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), holdEnv+"="+dir)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	if line, err := bufio.NewReader(out).ReadString('\n'); strings.TrimSpace(line) != "held" {
		t.Fatalf("the window said %q, %v", line, err)
	}
	if WindowCutOff(dir, testWinA) || !WindowHeld(dir, testWinA) {
		t.Fatal("a window that is open reads as cut off")
	}
	if _, err := ClaimWindow(dir, testWinA); !errors.Is(err, ErrWindowTaken) {
		t.Fatalf("claiming an open window = %v, want ErrWindowTaken", err)
	}

	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	for i := 0; !WindowCutOff(dir, testWinA); i++ {
		if i == 100 {
			t.Fatal("a killed window never read as cut off")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if WindowHeld(dir, testWinA) {
		t.Error("a killed window reads as open")
	}
}

// ONE CLAIMER WINS, and a claim given back can be made again.
func TestOneWindowClaimsASession(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "windows")
	w, err := OpenWindow(dir, testWinA)
	if err != nil {
		t.Fatal(err)
	}
	w.Release() // as a crash leaves it

	type claim struct {
		r   *WindowRecord
		err error
	}
	got := make(chan claim, 4)
	for range cap(got) {
		go func() { r, err := ClaimWindow(dir, testWinA); got <- claim{r, err} }()
	}
	var won *WindowRecord
	for range cap(got) {
		c := <-got
		switch {
		case c.err == nil && won == nil:
			won = c.r
		case c.err == nil:
			t.Error("two windows claimed one session")
		case !errors.Is(c.err, ErrWindowTaken):
			t.Errorf("a losing claim = %v", c.err)
		}
	}
	if won == nil {
		t.Fatal("nobody could claim it")
	}
	won.Release()
	again, err := ClaimWindow(dir, testWinA)
	if err != nil {
		t.Fatalf("claiming after a release: %v", err)
	}
	again.Close()
}

// LEFT ON PURPOSE, there is nothing to bring back.
func TestAWindowLeftOnPurposeLeavesNoRecord(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "windows")
	w, err := OpenWindow(dir, testWinA)
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	w.Close() // twice is once
	(*WindowRecord)(nil).Close()
	if len(Windows(dir)) != 0 || WindowCutOff(dir, testWinA) {
		t.Errorf("records left: %v", Windows(dir))
	}
	if _, err := ClaimWindow(dir, testWinA); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("claiming a window that was left = %v, want not exist", err)
	}
	if WindowCutOff(dir, testWinB) || WindowCutOff(dir, "../../x") {
		t.Error("a window with no record reads as cut off")
	}
	if _, err := OpenWindow(dir, "../escape"); err == nil {
		t.Error("a name that is not a window id was opened")
	}
}

// CUT OFF AGAIN, IT IS TOLD ABOUT AGAIN: claiming forgets the telling.
func TestClaimingForgetsTheOffer(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "windows")
	w, err := OpenWindow(dir, testWinA)
	if err != nil {
		t.Fatal(err)
	}
	w.Release()
	if err := MarkWindowOffered(dir, testWinA); err != nil || !WindowOffered(dir, testWinA) {
		t.Fatalf("marking: %v", err)
	}
	c, err := ClaimWindow(dir, testWinA)
	if err != nil {
		t.Fatal(err)
	}
	if WindowOffered(dir, testWinA) {
		t.Error("a claimed session still reads as told about")
	}
	ForgetWindow(dir, testWinA) // open: refused
	if len(Windows(dir)) != 1 {
		t.Error("an open window's record was removed")
	}
	c.Release()
	ForgetWindow(dir, testWinA)
	if len(Windows(dir)) != 0 {
		t.Error("a forgotten window's record is still there")
	}
}
