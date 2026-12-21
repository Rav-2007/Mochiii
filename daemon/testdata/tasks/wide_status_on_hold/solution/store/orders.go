package store

import (
	"sort"
	"time"

	"example.com/shipdesk/model"
)

// CreateOrder saves a new order and returns it with its id.
func (s *Store) CreateOrder(o model.Order) model.Order {
	s.mu.Lock()
	defer s.mu.Unlock()
	o.ID, o.Status, o.CreatedAt = s.id("ord"), model.StatusNew, s.now()
	s.orders[o.ID] = o
	s.record(o.ID, "created")
	return o
}

// Order returns one order.
func (s *Store) Order(id string) (model.Order, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.orders[id]
	if !ok {
		return model.Order{}, ErrNotFound
	}
	return o, nil
}

// Orders returns every order, by id.
func (s *Store) Orders() []model.Order {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]model.Order, 0, len(s.orders))
	for _, o := range s.orders {
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// MoveOrder takes an order to another status, if it can go there.
func (s *Store) MoveOrder(id string, to model.Status) (model.Order, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.orders[id]
	if !ok {
		return model.Order{}, ErrNotFound
	}
	if !model.CanMove(o.Status, to) {
		return model.Order{}, ErrBadMove
	}
	if to == model.StatusPaid && o.PaidAt.IsZero() {
		o.PaidAt = s.now()
	}
	s.record(id, string(o.Status)+" to "+string(to))
	o.Status = to
	s.orders[id] = o
	return o, nil
}

// MarkReminded notes when the customer was reminded to pay.
func (s *Store) MarkReminded(id string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.orders[id]
	if !ok {
		return ErrNotFound
	}
	o.RemindedAt = at
	s.orders[id] = o
	s.record(id, "reminded")
	return nil
}
