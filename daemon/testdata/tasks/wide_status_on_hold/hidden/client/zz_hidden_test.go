package client

import (
	"context"
	"net/http"
	"testing"
)

func TestHiddenOnHold(t *testing.T) {
	if !(Order{Status: "on_hold"}).Open() {
		t.Error("an order on hold is open")
	}
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) { answer(w, 200, `{"id":"ord_0001","status":"on_hold"}`) })
	if o, err := c.SetStatus(context.Background(), "ord_0001", "on_hold"); err != nil || o.Status != "on_hold" {
		t.Errorf("SetStatus = %+v, %v", o, err)
	}
}
