package server

import (
	"net/http"

	"example.com/shipdesk/model"
)

// summaryRow is one status's orders.
type summaryRow struct {
	Status model.Status `json:"status"`
	Count  int          `json:"count"`
	Cents  int64        `json:"cents"`
}

func (s *Server) serveReports(w http.ResponseWriter, r *http.Request, path []string) {
	if r.Method != http.MethodGet || len(path) != 1 {
		writeError(w, codeNotFound, "no such call")
		return
	}
	switch path[0] {
	case "summary":
		writeJSON(w, http.StatusOK, map[string]any{"rows": summarize(s.store.Orders())})
	case "refunds":
		s.refundReport(w)
	default:
		writeError(w, codeNotFound, "no such call")
	}
}

// summarize counts orders by status, in the order orders go through them, with
// a row for every status.
func summarize(orders []model.Order) []summaryRow {
	rows := make([]summaryRow, len(model.AllStatuses))
	at := map[model.Status]int{}
	for i, st := range model.AllStatuses {
		rows[i].Status, at[st] = st, i
	}
	for _, o := range orders {
		i, ok := at[o.Status]
		if !ok {
			continue
		}
		rows[i].Count++
		rows[i].Cents += o.TotalCents()
	}
	return rows
}
