package server

import "example.com/shipdesk/model"

// ordersOfEmail are the orders placed with email (docs/emails.md).
func ordersOfEmail(orders []model.Order, email string) []model.Order {
	var out []model.Order
	for _, o := range orders {
		if o.Email == email {
			out = append(out, o)
		}
	}
	return out
}
