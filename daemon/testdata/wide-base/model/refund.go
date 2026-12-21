package model

import "time"

// Refund is money given back on an order.
type Refund struct {
	ID        string    `json:"id"`
	OrderID   string    `json:"order_id"`
	Cents     int64     `json:"cents"`
	Reason    string    `json:"reason"`
	CreatedAt time.Time `json:"created_at"`
}

// SumRefunds adds refunds up, in cents.
func SumRefunds(refunds []Refund) int64 {
	var total int64
	for _, r := range refunds {
		total += r.Cents
	}
	return total
}
