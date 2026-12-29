//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A SAVE OUTLASTS A READ: a record held open by a reader when it is saved
// is replaced once the reader lets go, not left at its old content.
//
// Neuter check: make replaceFile a bare os.Rename and the save fails with
// "Access is denied".
func TestASaveOutlastsAReadOfTheSameFile(t *testing.T) {
	dir := t.TempDir()
	if err := writeTaskFile(dir, "ledger.json", []byte("old")); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(dir, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	go func() {
		defer close(released)
		time.Sleep(40 * time.Millisecond)
		_ = f.Close()
	}()
	err = writeTaskFile(dir, "ledger.json", []byte("new"))
	<-released
	if err != nil {
		t.Fatalf("the save lost to a read: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "ledger.json"))
	if err != nil || string(got) != "new" {
		t.Fatalf("the record holds %q (%v), want the new save", got, err)
	}
}
