package worker

import (
	"context"
	"time"

	"example.com/shipdesk/model"
	"example.com/shipdesk/notify"
	"example.com/shipdesk/store"
)

// remindAfter is how old an unpaid order is when its customer is reminded.
const remindAfter = 3 * 24 * time.Hour

// Mailer sends one message.
type Mailer func(notify.Message) error

// needsReminder reports whether an order's customer is to be reminded now.
func needsReminder(o model.Order, now time.Time) bool {
	switch o.Status {
	case model.StatusPaid, model.StatusPacked, model.StatusOnHold, model.StatusShipped, model.StatusDelivered, model.StatusCancelled:
		return false
	}
	return o.RemindedAt.IsZero() && now.Sub(o.CreatedAt) >= remindAfter
}

// ReminderJob reminds every customer whose order is waiting for payment.
func ReminderJob(s *store.Store, send Mailer, now func() time.Time) Job {
	return Job{Name: "reminders", Run: func(ctx context.Context) error {
		for _, o := range s.Orders() {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !needsReminder(o, now()) {
				continue
			}
			if err := send(notify.Reminder(o)); err != nil {
				return &JobError{Code: "unavailable", Err: err}
			}
			if err := s.MarkReminded(o.ID, now()); err != nil {
				return &JobError{Code: "internal", Err: err}
			}
		}
		return nil
	}}
}
