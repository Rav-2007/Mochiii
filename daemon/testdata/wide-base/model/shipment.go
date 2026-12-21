package model

import (
	"fmt"
	"time"
)

// Shipment is one parcel of an order.
type Shipment struct {
	ID       string    `json:"id"`
	OrderID  string    `json:"order_id"`
	Carrier  string    `json:"carrier"`
	Tracking string    `json:"tracking"`
	SentAt   time.Time `json:"sent_at"`
}

// carriers is each carrier's tracking page.
var carriers = map[string]string{
	"dhl":    "https://track.example.com/dhl/%s",
	"ups":    "https://track.example.com/ups/%s",
	"postnl": "https://track.example.com/postnl/%s",
}

// KnownCarrier reports whether a shipment can go by this carrier.
func KnownCarrier(name string) bool {
	_, ok := carriers[name]
	return ok
}

// TrackingURL is the page that follows the parcel, or "".
func (s Shipment) TrackingURL() string {
	page, ok := carriers[s.Carrier]
	if !ok || s.Tracking == "" {
		return ""
	}
	return fmt.Sprintf(page, s.Tracking)
}
