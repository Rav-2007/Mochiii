package store

import (
	"testing"
	"time"

	"example.com/shipdesk/model"
)

func fixed() time.Time { return time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC) }

func paidOrder(t *testing.T, s *Store) model.Order {
	t.Helper()
	o := s.CreateOrder(model.Order{CustomerID: "c1", Lines: []model.Line{{SKU: "mug", Quantity: 1, UnitCents: 1000}}})
	o, err := s.MoveOrder(o.ID, model.StatusPaid)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestMoveOrder(t *testing.T) {
	s := New(fixed)
	o := paidOrder(t, s)
	if o.PaidAt != fixed() {
		t.Errorf("PaidAt = %v", o.PaidAt)
	}
	if _, err := s.MoveOrder(o.ID, model.StatusDelivered); err != ErrBadMove {
		t.Errorf("paid to delivered: %v", err)
	}
}

func TestRefundsStopAtWhatWasPaid(t *testing.T) {
	s := New(fixed)
	o := paidOrder(t, s)
	if _, err := s.Refund(o.ID, 400, "chipped"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Refund(o.ID, 700, "again"); err != ErrTooMuch {
		t.Errorf("more than is left: %v", err)
	}
	if _, err := s.Refund(o.ID, 600, "the rest"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Refund(o.ID, 1, "more"); err != ErrRefunded {
		t.Errorf("after a full refund: %v", err)
	}
}

func TestAudit(t *testing.T) {
	s := New(fixed)
	o := paidOrder(t, s)
	if got := s.Audit(o.ID); len(got) != 2 || got[1].What != "new to paid" {
		t.Errorf("Audit = %+v", got)
	}
}
