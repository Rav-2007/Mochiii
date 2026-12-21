# Shipdesk

Takes orders, ships them, refunds them, and tells partners about it.

| Folder | What is there |
|---|---|
| `server/` | the HTTP API |
| `client/` | the Go client library partners use |
| `worker/` | background jobs: reminders, webhooks, settlement, exports |
| `store/` | the data, in memory |
| `model/`, `money/`, `notify/` | shared types, amounts, message texts |
| `docs/` | the rules the three parts must agree on |

Run the tests with `go test ./...`.
