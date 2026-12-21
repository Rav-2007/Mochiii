package server

import (
	"fmt"
	"net/url"
	"strconv"

	"example.com/shipdesk/model"
)

const (
	defaultLimit = 20
	maxLimit     = 100
)

// orderPage is one page of orders. Next is the id of its last item, or "" on
// the last page (docs/api.md).
type orderPage struct {
	Items []model.Order `json:"items"`
	Next  string        `json:"next"`
}

// pageParams reads after and limit.
func pageParams(q url.Values) (after string, limit int, err error) {
	limit = defaultLimit
	if v := q.Get("limit"); v != "" {
		limit, err = strconv.Atoi(v)
		if err != nil || limit < 1 || limit > maxLimit {
			return "", 0, fmt.Errorf("limit is 1 to %d", maxLimit)
		}
	}
	return q.Get("after"), limit, nil
}

// pageOf cuts one page out of orders, which are sorted by id.
func pageOf(orders []model.Order, after string, limit int) orderPage {
	page := orderPage{Items: []model.Order{}}
	for _, o := range orders {
		if o.ID <= after {
			continue
		}
		if len(page.Items) == limit {
			page.Next = page.Items[limit-1].ID
			break
		}
		page.Items = append(page.Items, o)
	}
	return page
}
