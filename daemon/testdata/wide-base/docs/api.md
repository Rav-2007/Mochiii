# HTTP API

Every answer is JSON. Amounts are whole cents.

| Call | What it does |
|---|---|
| `POST /v1/orders` | creates an order; send an `Idempotency-Key` |
| `GET /v1/orders?after=&limit=` | lists orders by id |
| `GET /v1/orders/{id}` | one order |
| `POST /v1/orders/{id}/status` | moves an order to another status |
| `POST /v1/orders/{id}/refunds` | refunds part or all of an order |
| `GET /v1/orders/{id}/refunds` | lists an order's refunds |
| `POST /v1/orders/{id}/shipments` | records a shipment |
| `GET /v1/reports/summary` | counts and totals by status |
| `POST /v1/webhooks/test` | shows the headers a webhook with this body would carry |

## Idempotency

A request that creates something carries an `Idempotency-Key` header. The server answers a
repeated key with the first answer and creates nothing. One logical request has one key, however
many times it is sent.

## Pages

A list answers `{"items": [...], "next": "<id>"}`. `next` is the id of the last item on this page,
and is empty on the last page. Passing it as `after` gives the items that follow it. Every item is on
exactly one page. `limit` is 1 to 100, and 20 when it is missing.
