package notify

import (
	"strings"
	"testing"

	"example.com/shipdesk/model"
)

func TestReminderNamesTheAmount(t *testing.T) {
	m := Reminder(model.Order{ID: "o1", Email: "a@example.com", Lines: []model.Line{{SKU: "mug", Quantity: 2, UnitCents: 950}}})
	if m.To != "a@example.com" || !strings.Contains(m.Body, "19.00") {
		t.Errorf("Reminder = %+v", m)
	}
}
