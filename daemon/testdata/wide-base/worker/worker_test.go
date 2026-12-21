package worker

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"example.com/shipdesk/model"
	"example.com/shipdesk/notify"
	"example.com/shipdesk/store"
)

func at(day int) func() time.Time {
	return func() time.Time { return time.Date(2026, 3, day, 9, 0, 0, 0, time.UTC) }
}

func newTestQueue() (*Queue, *[]time.Duration) {
	q := NewQueue()
	var waits []time.Duration
	q.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	return q, &waits
}

func mugs(s *store.Store) model.Order {
	return s.CreateOrder(model.Order{CustomerID: "c1", Email: "a@example.com",
		Lines: []model.Line{{SKU: "mug", Quantity: 2, UnitCents: 950}}})
}

func TestAJobThatRecoversSucceeds(t *testing.T) {
	q, waits := newTestQueue()
	runs := 0
	q.Add(Job{Name: "j", Run: func(context.Context) error {
		if runs++; runs < 3 {
			return &JobError{Code: "unavailable", Err: errors.New("down")}
		}
		return nil
	}})
	n, err := q.RunAll(context.Background())
	if n != 1 || err != nil || len(*waits) != 2 || (*waits)[1] != 4*time.Second {
		t.Errorf("succeeded %d, %v, waits %v", n, err, *waits)
	}
}

func TestAMistakeFailsAtOnce(t *testing.T) {
	q, waits := newTestQueue()
	q.Add(Job{Name: "j", Run: func(context.Context) error { return &JobError{Code: "invalid_request", Err: errors.New("bad")} }})
	_, _ = q.RunAll(context.Background())
	if f := q.Failed(); len(f) != 1 || f[0].Tries != 1 || len(*waits) != 0 {
		t.Errorf("failed %+v, waits %v", f, *waits)
	}
}

func TestOneReminderAfterThreeDays(t *testing.T) {
	s := store.New(at(1))
	mugs(s)
	var sent []notify.Message
	job := ReminderJob(s, func(m notify.Message) error { sent = append(sent, m); return nil }, at(4))
	for i := 0; i < 2; i++ {
		if err := job.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(sent) != 1 {
		t.Errorf("%d reminders", len(sent))
	}
}

// partner answers a webhook in the test's own process, with no network.
type partner struct{ got http.Header }

func (p *partner) RoundTrip(r *http.Request) (*http.Response, error) {
	p.got = r.Header
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
}

func TestAWebhookIsSent(t *testing.T) {
	p := &partner{}
	job := WebhookJob(Partner{URL: "http://partner.test", Secret: []byte("s")},
		Event{Type: "order.shipped", OrderID: "ord_0001"}, &http.Client{Transport: p}, at(2))
	if err := job.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if p.got.Get("Shipdesk-Timestamp") == "" || p.got.Get("Shipdesk-Signature") == "" {
		t.Errorf("headers = %v", p.got)
	}
}

func TestSettleByDay(t *testing.T) {
	s := store.New(at(2))
	o := mugs(s)
	if _, err := s.MoveOrder(o.ID, model.StatusPaid); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Refund(o.ID, 500, "chipped"); err != nil {
		t.Fatal(err)
	}
	days := Settle(s)
	if len(days) != 1 || days[0].Date != "2026-03-02" || days[0].Net() != 1400 {
		t.Errorf("days = %+v", days)
	}
}

func TestExport(t *testing.T) {
	s := store.New(at(2))
	mugs(s)
	var b strings.Builder
	if err := ExportOrders(&b, s); err != nil || !strings.Contains(b.String(), "ord_0001,c1,New,19.00,0.00") {
		t.Errorf("export = %q, %v", b.String(), err)
	}
}
