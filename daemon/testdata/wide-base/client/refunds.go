package client

import (
	"context"
	"net/http"
	"net/url"

	"example.com/shipdesk/model"
	"example.com/shipdesk/money"
)

// Refund gives part of an order's money back. amount is a decimal, "10.50".
func (c *Client) Refund(ctx context.Context, orderID, amount, reason string) (model.Refund, error) {
	cents, err := money.Parse(amount)
	if err != nil {
		return model.Refund{}, err
	}
	var out model.Refund
	err = c.call(ctx, http.MethodPost, "/v1/orders/"+url.PathEscape(orderID)+"/refunds",
		map[string]any{"cents": cents, "reason": reason}, &out)
	return out, err
}

// Refunds lists an order's refunds.
func (c *Client) Refunds(ctx context.Context, orderID string) ([]model.Refund, error) {
	var out struct {
		Items []model.Refund `json:"items"`
	}
	err := c.call(ctx, http.MethodGet, "/v1/orders/"+url.PathEscape(orderID)+"/refunds", nil, &out)
	return out.Items, err
}
