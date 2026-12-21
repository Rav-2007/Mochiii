package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"example.com/shipdesk/model"
)

// Order is an order as partners see it.
type Order struct {
	ID         string       `json:"id"`
	CustomerID string       `json:"customer_id"`
	Email      string       `json:"email"`
	Status     string       `json:"status"`
	Lines      []model.Line `json:"lines"`
	CreatedAt  time.Time    `json:"created_at"`
}

// openStatuses is the statuses of an order somebody still has to act on
// (docs/statuses.md).
var openStatuses = map[string]bool{"new": true, "paid": true, "packed": true, "on_hold": true}

// Open reports whether somebody still has to do something about the order.
func (o Order) Open() bool { return openStatuses[o.Status] }

// NewOrder is what CreateOrder sends.
type NewOrder struct {
	CustomerID string       `json:"customer_id"`
	Email      string       `json:"email"`
	Lines      []model.Line `json:"lines"`
}

// CreateOrder creates an order.
func (c *Client) CreateOrder(ctx context.Context, in NewOrder) (Order, error) {
	var out Order
	err := c.call(ctx, http.MethodPost, "/v1/orders", in, &out)
	return out, err
}

// Order fetches one order.
func (c *Client) Order(ctx context.Context, id string) (Order, error) {
	var out Order
	err := c.call(ctx, http.MethodGet, "/v1/orders/"+url.PathEscape(id), nil, &out)
	return out, err
}

// settable is the statuses SetStatus takes. An order is shipped by adding a
// shipment, so "shipped" is not one of them.
var settable = map[string]bool{"paid": true, "packed": true, "on_hold": true, "delivered": true, "cancelled": true}

// SetStatus moves an order to another status.
func (c *Client) SetStatus(ctx context.Context, id, status string) (Order, error) {
	if !settable[status] {
		return Order{}, fmt.Errorf("shipdesk: an order cannot be set to %q", status)
	}
	var out Order
	err := c.call(ctx, http.MethodPost, "/v1/orders/"+url.PathEscape(id)+"/status", map[string]string{"status": status}, &out)
	return out, err
}

// Orders calls each with every order, a page at a time, until each returns
// false.
func (c *Client) Orders(ctx context.Context, pageSize int, each func(Order) bool) error {
	after := ""
	for {
		q := url.Values{"limit": {strconv.Itoa(pageSize)}}
		if after != "" {
			q.Set("after", after)
		}
		var page struct {
			Items []Order `json:"items"`
			Next  string  `json:"next"`
		}
		if err := c.call(ctx, http.MethodGet, "/v1/orders?"+q.Encode(), nil, &page); err != nil {
			return err
		}
		for _, o := range page.Items {
			if !each(o) {
				return nil
			}
		}
		if page.Next == "" {
			return nil
		}
		after = page.Next
	}
}
