# Background jobs

## Trying again

A failed job is tried at most **5 times in all**, counting the first. It waits before each new try:
2 s, then 4 s, 8 s, 16 s, doubling each time and **never more than 60 s**. A job whose error is not
worth trying again (see [errors.md](errors.md)) fails at once. A job that has failed for good is on
the failed list, with its last error.

## Reminders

An unpaid order gets one reminder when it is 3 days old. Orders that are paid, on hold, shipped,
delivered or cancelled get none.

## Settlement

Settlement adds up what was paid less what was refunded, for each day, in UTC.
