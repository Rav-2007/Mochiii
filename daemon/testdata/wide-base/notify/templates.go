// Package notify writes the messages customers get.
package notify

import (
	"fmt"

	"example.com/shipdesk/model"
	"example.com/shipdesk/money"
)

// Message is one mail to a customer.
type Message struct {
	To, Subject, Body string
}

// Reminder asks a customer to pay for an order.
func Reminder(o model.Order) Message {
	return Message{To: o.Email, Subject: "Your order " + o.ID + " is waiting for payment",
		Body: fmt.Sprintf("Order %s comes to %s. It ships once it is paid.", o.ID, money.Format(o.TotalCents()))}
}

// Shipped tells a customer their parcel is on its way.
func Shipped(o model.Order, s model.Shipment) Message {
	body := fmt.Sprintf("Order %s is on its way with %s.", o.ID, s.Carrier)
	if page := s.TrackingURL(); page != "" {
		body += " Follow it at " + page
	}
	return Message{To: o.Email, Subject: "Your order " + o.ID + " has shipped", Body: body}
}

// Refunded tells a customer how much they get back.
func Refunded(o model.Order, r model.Refund) Message {
	return Message{To: o.Email, Subject: "A refund for your order " + o.ID,
		Body: fmt.Sprintf("You get %s back for order %s. Reason: %s", money.Format(r.Cents), o.ID, r.Reason)}
}
