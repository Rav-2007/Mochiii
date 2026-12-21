package model

import "testing"

func TestTotalCents(t *testing.T) {
	o := Order{Lines: []Line{{SKU: "mug", Quantity: 2, UnitCents: 950}, {SKU: "tea", Quantity: 1, UnitCents: 425}}}
	if got := o.TotalCents(); got != 2325 {
		t.Errorf("TotalCents = %d, want 2325", got)
	}
}

func TestValidate(t *testing.T) {
	good := Order{CustomerID: "c1", Lines: []Line{{SKU: "mug", Quantity: 1, UnitCents: 950}}}
	if err := good.Validate(); err != nil {
		t.Errorf("a good order: %v", err)
	}
	if err := (Order{CustomerID: "c1"}).Validate(); err != ErrNoLines {
		t.Errorf("no lines: %v", err)
	}
}

func TestCanMove(t *testing.T) {
	if !CanMove(StatusPacked, StatusShipped) || CanMove(StatusShipped, StatusCancelled) {
		t.Error("packed orders ship, and shipped ones cannot be cancelled")
	}
}

func TestTrackingURL(t *testing.T) {
	s := Shipment{Carrier: "dhl", Tracking: "AB1"}
	if got := s.TrackingURL(); got != "https://track.example.com/dhl/AB1" {
		t.Errorf("TrackingURL = %q", got)
	}
}
