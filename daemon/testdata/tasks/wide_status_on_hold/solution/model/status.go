package model

// Status is where an order is on its way to the customer. docs/statuses.md
// has the rules.
type Status string

const (
	StatusNew       Status = "new"
	StatusPaid      Status = "paid"
	StatusPacked    Status = "packed"
	StatusOnHold    Status = "on_hold"
	StatusShipped   Status = "shipped"
	StatusDelivered Status = "delivered"
	StatusCancelled Status = "cancelled"
)

// AllStatuses is every status, in the order an order goes through them.
var AllStatuses = []Status{StatusNew, StatusPaid, StatusPacked, StatusOnHold, StatusShipped, StatusDelivered, StatusCancelled}

// moves is which statuses each status can move to.
var moves = map[Status][]Status{
	StatusNew:     {StatusPaid, StatusCancelled},
	StatusPaid:    {StatusPacked, StatusOnHold, StatusCancelled},
	StatusPacked:  {StatusShipped, StatusOnHold, StatusCancelled},
	StatusOnHold:  {StatusPaid, StatusCancelled},
	StatusShipped: {StatusDelivered},
}

// CanMove reports whether an order can go from one status to another.
func CanMove(from, to Status) bool {
	for _, s := range moves[from] {
		if s == to {
			return true
		}
	}
	return false
}

// Known reports whether s is a status at all.
func (s Status) Known() bool {
	for _, k := range AllStatuses {
		if k == s {
			return true
		}
	}
	return false
}
