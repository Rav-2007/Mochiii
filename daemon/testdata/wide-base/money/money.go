// Package money formats and reads amounts held as whole cents.
package money

import (
	"fmt"
	"strconv"
	"strings"
)

// Format writes cents as a decimal amount: 1050 is "10.50".
func Format(cents int64) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	return fmt.Sprintf("%s%d.%02d", sign, cents/100, cents%100)
}

// Parse reads a decimal amount with at most two decimals into cents.
func Parse(s string) (int64, error) {
	text := strings.TrimSpace(s)
	negative := strings.HasPrefix(text, "-")
	text = strings.TrimPrefix(text, "-")
	whole, decimals, _ := strings.Cut(text, ".")
	if len(decimals) > 2 || whole == "" {
		return 0, fmt.Errorf("%q is not an amount", s)
	}
	for len(decimals) < 2 {
		decimals += "0"
	}
	cents, err := strconv.ParseUint(whole+decimals, 10, 62)
	if err != nil {
		return 0, fmt.Errorf("%q is not an amount", s)
	}
	if negative {
		return -int64(cents), nil
	}
	return int64(cents), nil
}
