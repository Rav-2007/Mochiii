# Order statuses

| Status | Label | Open? | Can move to |
|---|---|---|---|
| `new` | New | yes | `paid`, `cancelled` |
| `paid` | Paid | yes | `packed`, `cancelled` |
| `packed` | Packed | yes | `shipped`, `cancelled` |
| `shipped` | Shipped | no | `delivered` |
| `delivered` | Delivered | no | nothing |
| `cancelled` | Cancelled | no | nothing |

An open order is one somebody still has to do something about.
