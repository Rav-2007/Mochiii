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
| `GET /v1/orders/{id}/shipments` | lists an order's shipments (new) |
| `GET /v1/orders/{id}/audit` | what happened to an order (new) |
| `GET /v1/orders/{id}/balance` | what an order was paid, refunded and still holds (new) |
| `GET /v1/reports/refunds` | every refund's count and total (new) |
| `POST /v1/webhooks/test` | shows the headers a webhook with this body would carry |

## Idempotency

A request that creates something carries an `Idempotency-Key` header. The server answers a
repeated key with the first answer and creates nothing. One logical request has one key, however
many times it is sent.

## Pages

A list answers `{"items": [...], "next": "<id>"}`. `next` is the id of the last item on this page,
and is empty on the last page. Passing it as `after` gives the items that follow it. Every item is on
exactly one page. `limit` is 1 to 100, and 20 when it is missing.

## The four new calls

Each has a handler of its own in `server/`, which answers `internal` until it is built. An order id
that does not exist answers `not_found`, like every other call on one order.

- `GET /v1/orders/{id}/shipments` answers `{"shipments": [...]}`: the order's shipments, oldest
  first, each as `POST /v1/orders/{id}/shipments` answered it. An order with none answers
  `{"shipments": []}`, never `null`.
- `GET /v1/orders/{id}/audit` answers `{"entries": [{"at": "<RFC 3339>", "what": "..."}]}`: what
  happened to the order, oldest first, from the store's audit trail.
- `GET /v1/orders/{id}/balance` answers `{"paid_cents": P, "refunded_cents": R, "balance_cents": P - R}`.
  `paid_cents` is the order's total once it has been paid, and 0 while it is `new` or was
  `cancelled` before it was paid.
- `GET /v1/reports/refunds` answers `{"count": N, "cents": C}`: every refund of every order.
