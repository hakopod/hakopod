package api

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"time"
)

const (
	// Messages in flight. A receiver that does not answer holds one for up to 15
	// seconds; store.ClaimNotification limits how many one project can hold.
	notificationsAtOnce = 6
	// Projects remembered for taking turns.
	notificationTurns = 1000
)

// notificationSender delivers queued messages. Projects take turns, so a slow
// receiver delays only the messages of its own project.
type notificationSender struct {
	slots   chan struct{}
	running sync.WaitGroup
	turns   []string // projects by their last turn, the oldest first
}

func newNotificationSender() *notificationSender {
	return &notificationSender{slots: make(chan struct{}, notificationsAtOnce)}
}

func (s *Server) RunNotifications(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	client := notificationClient()
	defer client.CloseIdleConnections()
	sender := newNotificationSender()
	defer sender.running.Wait()
	for {
		s.deliverNotifications(ctx, client, sender)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// deliverNotifications starts a delivery for every free slot and does not wait
// for the receivers.
func (s *Server) deliverNotifications(parent context.Context, client *http.Client, sender *notificationSender) {
	cleanup, cancel := context.WithTimeout(parent, 3*time.Second)
	_ = s.Store.PruneNotifications(cleanup)
	cancel()
	for range notificationsAtOnce {
		select {
		case sender.slots <- struct{}{}:
		default:
			return
		}
		claim, cancel := context.WithTimeout(parent, 3*time.Second)
		d, err := s.Store.ClaimNotification(claim, sender.turns)
		cancel()
		if err != nil || d == nil {
			<-sender.slots
			return
		}
		sender.turns = append(slices.DeleteFunc(sender.turns, func(p string) bool { return p == d.Project }), d.Project)
		if len(sender.turns) > notificationTurns {
			sender.turns = sender.turns[1:]
		}
		sender.running.Go(func() {
			defer func() { <-sender.slots }()
			ctx, cancel := context.WithTimeout(parent, 15*time.Second)
			outcome, message := s.deliverNotification(ctx, client, *d)
			cancel()
			finish, stop := context.WithTimeout(parent, 3*time.Second)
			defer stop()
			_ = s.Store.FinishNotification(finish, *d, outcome, message)
		})
	}
}
