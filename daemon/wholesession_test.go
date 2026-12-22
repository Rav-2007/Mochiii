package main

import "testing"

// foldAtTheOldCount makes folds come after six short exchanges, as the removed
// twelve-message count did, for the length of one test: the fold tests are about
// how a fold is made, and would otherwise need chats hundreds of kilobytes long.
func foldAtTheOldCount(t *testing.T) {
	t.Helper()
	was := historyCountCap
	historyCountCap = maxHistoryTurns
	t.Cleanup(func() { historyCountCap = was })
}
