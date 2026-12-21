# Order statuses

| Status | Label | Open? | Can move to |
|---|---|---|---|
| `new` | New | yes | `paid`, `cancelled` |
| `paid` | Paid | yes | `packed`, `on_hold`, `cancelled` |
| `packed` | Packed | yes | `shipped`, `on_hold`, `cancelled` |
| `on_hold` | On hold | yes | `paid`, `cancelled` |
| `shipped` | Shipped | no | `delivered` |
| `delivered` | Delivered | no | nothing |
| `cancelled` | Cancelled | no | nothing |

An open order is one somebody still has to do something about.

An order on hold has been paid and is waiting for an answer about it. Partners can put an order on
hold and take it off again. Taking it off moves it back to `paid`; that is not a new payment, so the
time it was paid stays what it was.
