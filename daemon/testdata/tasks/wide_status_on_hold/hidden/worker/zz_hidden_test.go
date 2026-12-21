package worker

import (
	"context"
	"strings"
	"testing"

	"example.com/shipdesk/model"
	"example.com/shipdesk/notify"
	"example.com/shipdesk/store"
)

func TestHiddenOnHold(t *testing.T) {
	s := store.New(at(1))
	o := mugs(s)
	for _, to := range []model.Status{"paid", "on_hold"} {
		if _, err := s.MoveOrder(o.ID, to); err != nil {
			t.Fatal(err)
		}
	}
	sent := 0
	if err := ReminderJob(s, func(notify.Message) error { sent++; return nil }, at(9)).Run(context.Background()); err != nil || sent != 0 {
		t.Errorf("%d reminders for an order on hold, %v", sent, err)
	}
	var b strings.Builder
	if err := ExportOrders(&b, s); err != nil || !strings.Contains(b.String(), ",On hold,") {
		t.Errorf("export = %q, %v", b.String(), err)
	}
}
