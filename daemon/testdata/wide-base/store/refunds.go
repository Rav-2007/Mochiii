package store

import "example.com/shipdesk/model"

// Refund gives part of an order's money back.
func (s *Store) Refund(orderID string, cents int64, reason string) (model.Refund, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.orders[orderID]
	if !ok {
		return model.Refund{}, ErrNotFound
	}
	left := o.TotalCents() - model.SumRefunds(s.refunds[orderID])
	if o.PaidAt.IsZero() {
		left = 0
	}
	if left == 0 && !o.PaidAt.IsZero() {
		return model.Refund{}, ErrRefunded
	}
	if cents > left {
		return model.Refund{}, ErrTooMuch
	}
	r := model.Refund{ID: s.id("ref"), OrderID: orderID, Cents: cents, Reason: reason, CreatedAt: s.now()}
	s.refunds[orderID] = append(s.refunds[orderID], r)
	s.record(orderID, "refunded")
	return r, nil
}

// Refunds lists an order's refunds, oldest first.
func (s *Store) Refunds(orderID string) []model.Refund {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]model.Refund(nil), s.refunds[orderID]...)
}
