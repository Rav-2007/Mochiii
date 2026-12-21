package store

import "time"

// AuditEntry is one thing that happened to an order.
type AuditEntry struct {
	At      time.Time
	OrderID string
	What    string
}

// record adds to the audit trail. The caller holds the lock.
func (s *Store) record(orderID, what string) {
	s.audit = append(s.audit, AuditEntry{At: s.now(), OrderID: orderID, What: what})
}

// Audit is what happened to one order, oldest first.
func (s *Store) Audit(orderID string) []AuditEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []AuditEntry
	for _, e := range s.audit {
		if e.OrderID == orderID {
			out = append(out, e)
		}
	}
	return out
}
