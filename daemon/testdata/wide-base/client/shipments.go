package client

import (
	"context"
	"net/http"
	"net/url"

	"example.com/shipdesk/model"
)

// Ship records a parcel, which moves a packed order to shipped.
func (c *Client) Ship(ctx context.Context, orderID, carrier, tracking string) (model.Shipment, error) {
	var out model.Shipment
	err := c.call(ctx, http.MethodPost, "/v1/orders/"+url.PathEscape(orderID)+"/shipments",
		map[string]string{"carrier": carrier, "tracking": tracking}, &out)
	return out, err
}
