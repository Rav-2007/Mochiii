package store

import "example.com/shipdesk/model"

// AddShipment records a parcel of an order.
func (s *Store) AddShipment(orderID, carrier, tracking string) (model.Shipment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.orders[orderID]; !ok {
		return model.Shipment{}, ErrNotFound
	}
	sh := model.Shipment{ID: s.id("shp"), OrderID: orderID, Carrier: carrier, Tracking: tracking, SentAt: s.now()}
	s.shipments[orderID] = append(s.shipments[orderID], sh)
	s.record(orderID, "parcel "+sh.ID)
	return sh, nil
}

// Shipments lists an order's parcels, oldest first.
func (s *Store) Shipments(orderID string) []model.Shipment {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]model.Shipment(nil), s.shipments[orderID]...)
}
