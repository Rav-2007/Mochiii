package server

import (
	"strings"

	"example.com/shipdesk/model"
)

// ordersOfEmail are the orders placed with email (docs/emails.md).
func ordersOfEmail(orders []model.Order, email string) []model.Order {
	var out []model.Order
	for _, o := range orders {
		if strings.EqualFold(strings.TrimSpace(o.Email), strings.TrimSpace(email)) {
			out = append(out, o)
		}
	}
	return out
}
