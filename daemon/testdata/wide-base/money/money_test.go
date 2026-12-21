package money

import "testing"

func TestFormatAndParse(t *testing.T) {
	for cents, text := range map[int64]string{0: "0.00", 5: "0.05", 1050: "10.50", -250: "-2.50"} {
		if got := Format(cents); got != text {
			t.Errorf("Format(%d) = %q, want %q", cents, got, text)
		}
		if got, err := Parse(text); err != nil || got != cents {
			t.Errorf("Parse(%q) = %d, %v", text, got, err)
		}
	}
	if _, err := Parse("1.234"); err == nil {
		t.Error("three decimals were accepted")
	}
}
