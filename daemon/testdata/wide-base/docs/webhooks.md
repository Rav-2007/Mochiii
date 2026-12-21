# Webhooks

A webhook is a `POST` with a JSON body and two headers:

| Header | Value |
|---|---|
| `Shipdesk-Timestamp` | when it was signed, in whole seconds since 1970 (UTC) |
| `Shipdesk-Signature` | `v1=` and the signature in lower-case hex |

The signature is HMAC-SHA256, keyed with the partner's secret, of the timestamp header's text, a full
stop, and the body exactly as sent: `1700000000.{"type":"order.shipped"}`.

A receiver refuses a webhook whose timestamp is more than 5 minutes from its own clock, in either
direction, and compares signatures in constant time.
