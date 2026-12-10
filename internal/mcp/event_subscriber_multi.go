package mcp

import (
	"context"
	"sync"

	"wefthq.dev/weft/internal/taskevents"
)

type compositeEventSubscriber struct {
	subscribers []taskevents.Subscriber
	events      chan taskevents.Event
	startOnce   sync.Once
	closeOnce   sync.Once
	wg          sync.WaitGroup
}

// NewCompositeEventSubscriber fans multiple event subscribers into a single
// stream for the daemon tool.
func NewCompositeEventSubscriber(subscribers ...taskevents.Subscriber) taskevents.Subscriber {
	filtered := make([]taskevents.Subscriber, 0, len(subscribers))
	for _, subscriber := range subscribers {
		if subscriber != nil {
			filtered = append(filtered, subscriber)
		}
	}
	if len(filtered) == 0 {
		return nil
	}
	if len(filtered) == 1 {
		return filtered[0]
	}
	return &compositeEventSubscriber{
		subscribers: filtered,
		events:      make(chan taskevents.Event, 32),
	}
}

func (s *compositeEventSubscriber) Subscribe(taskID string) {
	for _, subscriber := range s.subscribers {
		subscriber.Subscribe(taskID)
	}
	s.startOnce.Do(func() {
		for _, subscriber := range s.subscribers {
			s.wg.Add(1)
			go func(sub taskevents.Subscriber) {
				defer s.wg.Done()
				for evt := range sub.Events() {
					s.events <- evt
				}
			}(subscriber)
		}
	})
}

func (s *compositeEventSubscriber) Events() <-chan taskevents.Event {
	return s.events
}

func (s *compositeEventSubscriber) Close() error {
	if s == nil {
		return nil
	}

	var closeErr error
	s.closeOnce.Do(func() {
		for _, subscriber := range s.subscribers {
			closer, ok := subscriber.(interface{ Close() error })
			if !ok {
				continue
			}
			if err := closer.Close(); err != nil && closeErr == nil {
				closeErr = err
			}
		}
		s.wg.Wait()
		close(s.events)
	})
	return closeErr
}

func closeEventSubscriberOnDone(ctx context.Context, subscriber taskevents.Subscriber) {
	closer, ok := subscriber.(interface{ Close() error })
	if !ok {
		return
	}
	go func() {
		<-ctx.Done()
		_ = closer.Close()
	}()
}
