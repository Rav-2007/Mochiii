// Package store keeps the data, in memory.
package store

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"example.com/shipdesk/model"
)

var (
	ErrNotFound = errors.New("not found")
	// ErrBadMove is a status an order cannot go to from where it is.
	ErrBadMove = errors.New("an order cannot move to that status")
	// ErrTooMuch is a refund of more than is left of what was paid.
	ErrTooMuch  = errors.New("a refund cannot be more than what is left of the order")
	ErrRefunded = errors.New("the order is already refunded in full")
)

// Store is safe for use by many goroutines.
type Store struct {
	mu        sync.Mutex
	now       func() time.Time
	nextID    map[string]int
	orders    map[string]model.Order
	refunds   map[string][]model.Refund
	shipments map[string][]model.Shipment
	audit     []AuditEntry
}

// New returns an empty store that reads the time from now.
func New(now func() time.Time) *Store {
	return &Store{now: now, nextID: map[string]int{}, orders: map[string]model.Order{},
		refunds: map[string][]model.Refund{}, shipments: map[string][]model.Shipment{}}
}

// id hands out ids that sort in the order they were made: ord_0001, ord_0002.
func (s *Store) id(kind string) string {
	s.nextID[kind]++
	return fmt.Sprintf("%s_%04d", kind, s.nextID[kind])
}
