# Error codes

An error answer is `{"error": {"code": "...", "message": "...", "retryable": true}}`.

| Code | HTTP | Worth trying again? |
|---|---|---|
| `invalid_request` | 400 | no |
| `unauthorized` | 401 | no |
| `not_found` | 404 | no |
| `conflict` | 409 | no |
| `already_refunded` | 409 | no |
| `rate_limited` | 429 | yes |
| `internal` | 500 | no |
| `unavailable` | 503 | yes |
| `timeout` | 504 | yes |
| `store_busy` | 503 | yes |

`internal` is not tried again: it is a bug, and trying again repeats it. A code that is not in this
table is not tried again either.
