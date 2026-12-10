package escalation

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

// One worker creates the file while existing-only readers discover it. There is
// deliberately no initializer retry in this test: losing any open can lose the
// terminal escalation that the worker was about to record.
func TestConcurrentCreatorAndReadersPreserveEscalation(t *testing.T) {
	const rounds, readers = 50, 8
	for round := 0; round < rounds; round++ {
		path := filepath.Join(t.TempDir(), "daemon.db")
		start := make(chan struct{})
		created := make(chan struct{})
		errs := make(chan error, readers+1)
		var id string // published by closing created
		var wg sync.WaitGroup
		wg.Add(readers + 1)
		go func() {
			defer wg.Done()
			defer close(created)
			<-start
			writer, err := NewStore(path)
			if err != nil {
				errs <- fmt.Errorf("creator open: %w", err)
				return
			}
			defer func() { _ = writer.Close() }()
			row, err := writer.CreateEscalation(t.Context(), &Escalation{TaskID: "task", Question: "Concurrent initialization must preserve this question"})
			if err != nil {
				errs <- fmt.Errorf("creator write: %w", err)
				return
			}
			id = row.ID
		}()
		for i := 0; i < readers; i++ {
			go func() {
				defer wg.Done()
				<-start
				deadline := time.Now().Add(5 * time.Second)
				for {
					_, err := os.Stat(path)
					if err == nil {
						break
					}
					if !os.IsNotExist(err) || time.Now().After(deadline) {
						errs <- fmt.Errorf("reader %d waiting for file: %w", i, err)
						return
					}
					runtime.Gosched()
				}
				var provider EscalationProvider
				var closeStore func() error
				if i%2 == 0 {
					s, err := openExistingStore(path)
					if err != nil {
						errs <- fmt.Errorf("reader %d open existing: %w", i, err)
						return
					}
					provider, closeStore = s, s.Close
				} else {
					s := NewLazyStore(path)
					provider, closeStore = s, s.Close
				}
				defer func() { _ = closeStore() }()
				if _, err := provider.ListPendingEscalations(t.Context()); err != nil {
					errs <- fmt.Errorf("reader %d initial read: %w", i, err)
					return
				}
				<-created
				if id == "" {
					return
				} // creator error is reported independently
				rows, err := provider.ListPendingEscalations(t.Context())
				if err != nil {
					errs <- fmt.Errorf("reader %d final read: %w", i, err)
					return
				}
				if len(rows) != 1 || rows[0].ID != id {
					errs <- fmt.Errorf("reader %d lost creator escalation %s: %+v", i, id, rows)
				}
			}()
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Errorf("round %d: %v", round, err)
		}
		if t.Failed() {
			return
		}
	}
}

// Retain the supervisor's harsher new-file case as an additional boundary.
func TestConcurrentFirstCreators(t *testing.T) {
	const rounds, openers = 30, 4
	for round := 0; round < rounds; round++ {
		path := filepath.Join(t.TempDir(), "daemon.db")
		start := make(chan struct{})
		errs := make(chan error, openers)
		var wg sync.WaitGroup
		for i := 0; i < openers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				s, err := NewStore(path)
				if err == nil {
					err = s.Close()
				}
				errs <- err
			}()
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Errorf("round %d: %v", round, err)
			}
		}
		if t.Failed() {
			return
		}
	}
}
