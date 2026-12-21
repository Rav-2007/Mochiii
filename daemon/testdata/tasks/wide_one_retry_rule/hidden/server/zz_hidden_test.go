package server

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHiddenAnswersFollowTheTable(t *testing.T) {
	for code, want := range map[string]string{"store_busy": `"retryable":true`, "timeout": `"retryable":true`,
		"internal": `"retryable":false`, "conflict": `"retryable":false`} {
		w := httptest.NewRecorder()
		writeError(w, code, "m")
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %s", code, w.Body)
		}
	}
}
