package worker

import (
	"sort"
	"time"

	"example.com/shipdesk/store"
)

// Day is one day's money, in UTC.
type Day struct {
	Date     string // 2026-03-02
	Paid     int64
	Refunded int64
}

// Net is what is left of a day after its refunds.
func (d Day) Net() int64 { return d.Paid - d.Refunded }

// Settle adds up what was paid and refunded on each day, oldest first.
func Settle(s *store.Store) []Day {
	days := map[string]*Day{}
	on := func(t time.Time) *Day {
		date := t.UTC().Format("2006-01-02")
		if days[date] == nil {
			days[date] = &Day{Date: date}
		}
		return days[date]
	}
	for _, o := range s.Orders() {
		if !o.PaidAt.IsZero() {
			on(o.PaidAt).Paid += o.TotalCents()
		}
		for _, r := range s.Refunds(o.ID) {
			on(r.CreatedAt).Refunded += r.Cents
		}
	}
	out := make([]Day, 0, len(days))
	for _, d := range days {
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Date < out[j].Date })
	return out
}
