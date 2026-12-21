// Package model holds the types the server, the client and the worker share.
package model

import (
	"errors"
	"time"
)

// Line is one product on an order.
type Line struct {
	SKU      string `json:"sku"`
	Quantity int    `json:"quantity"`
	// UnitCents is the price of one, in cents.
	UnitCents int64 `json:"unit_cents"`
}

// Order is what a customer bought.
type Order struct {
	ID         string    `json:"id"`
	CustomerID string    `json:"customer_id"`
	Email      string    `json:"email"`
	Status     Status    `json:"status"`
	Lines      []Line    `json:"lines"`
	CreatedAt  time.Time `json:"created_at"`
	// PaidAt is zero until the order is paid.
	PaidAt time.Time `json:"paid_at"`
	// RemindedAt is zero until the customer was reminded to pay.
	RemindedAt time.Time `json:"reminded_at"`
}

// TotalCents is what the customer pays.
func (o Order) TotalCents() int64 {
	var total int64
	for _, l := range o.Lines {
		total += int64(l.Quantity) * l.UnitCents
	}
	return total
}

var (
	ErrNoCustomer = errors.New("an order needs a customer")
	ErrNoLines    = errors.New("an order needs at least one line")
	ErrBadLine    = errors.New("a line needs a product, a quantity over zero and a price that is not negative")
)

// Validate says why an order cannot be accepted, or nil.
func (o Order) Validate() error {
	if o.CustomerID == "" {
		return ErrNoCustomer
	}
	if len(o.Lines) == 0 {
		return ErrNoLines
	}
	for _, l := range o.Lines {
		if l.SKU == "" || l.Quantity <= 0 || l.UnitCents < 0 {
			return ErrBadLine
		}
	}
	return nil
}
