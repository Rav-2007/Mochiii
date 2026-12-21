// Command shipdesk serves the API and runs the reminders once an hour.
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"time"

	"example.com/shipdesk/notify"
	"example.com/shipdesk/server"
	"example.com/shipdesk/store"
	"example.com/shipdesk/worker"
)

func main() {
	s := store.New(time.Now)
	go func() {
		queue := worker.NewQueue()
		for range time.Tick(time.Hour) {
			queue.Add(worker.ReminderJob(s, logMail, time.Now))
			if _, err := queue.RunAll(context.Background()); err != nil {
				log.Print(err)
			}
		}
	}()
	log.Fatal(http.ListenAndServe("127.0.0.1:8080", server.New(s, time.Now, []byte(os.Getenv("SHIPDESK_SECRET")))))
}

func logMail(m notify.Message) error {
	log.Printf("to %s: %s", m.To, m.Subject)
	return nil
}
