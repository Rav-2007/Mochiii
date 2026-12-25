# Email addresses

An order carries the customer's email address as they typed it. Two addresses are **the same
address** when they are equal after the spaces around them are removed and letter case is ignored:
` A@Example.com ` and `a@example.com` are one address, `a@example.com` and `b@example.com` are two.

Everything that asks whether two addresses are the same follows this rule: finding a customer's
orders on the server, the Go client library's `EmailsMatch`, the reminder job's check that it has not
reminded an address already, and the unsubscribe list in `notify`.
