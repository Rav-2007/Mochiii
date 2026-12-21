package worker

import (
	"encoding/csv"
	"io"

	"example.com/shipdesk/model"
	"example.com/shipdesk/money"
	"example.com/shipdesk/store"
)

// statusLabel is how each status reads in an export (docs/statuses.md).
var statusLabel = map[model.Status]string{
	model.StatusNew:       "New",
	model.StatusPaid:      "Paid",
	model.StatusPacked:    "Packed",
	model.StatusOnHold:    "On hold",
	model.StatusShipped:   "Shipped",
	model.StatusDelivered: "Delivered",
	model.StatusCancelled: "Cancelled",
}

// ExportOrders writes every order as CSV.
func ExportOrders(w io.Writer, s *store.Store) error {
	out := csv.NewWriter(w)
	if err := out.Write([]string{"order", "customer", "status", "total", "refunded"}); err != nil {
		return err
	}
	for _, o := range s.Orders() {
		row := []string{o.ID, o.CustomerID, statusLabel[o.Status], money.Format(o.TotalCents()),
			money.Format(model.SumRefunds(s.Refunds(o.ID)))}
		if err := out.Write(row); err != nil {
			return err
		}
	}
	out.Flush()
	return out.Error()
}
