package controllerstore

import (
	"testing"
	"time"

	"wefthq.dev/weft/core/entity"
)

func reserve(t *testing.T, s *Store, key string, timeout time.Duration, at time.Time, want Decision) {
	t.Helper()
	got, err := s.Reserve(t.Context(), subject, key, timeout, at, Limits{})
	if err != nil || got != want {
		t.Fatalf("reserve %s: got %q, %v, want %q", key, got, err, want)
	}
}

func observe(t *testing.T, s *Store, o Observation, want bool) {
	t.Helper()
	got, err := s.Observe(t.Context(), subject, "a", o)
	if err != nil || got != want {
		t.Fatalf("released %v, %v, want %v", got, err, want)
	}
}

func TestConcurrentAndRolling24HourLimits(t *testing.T) {
	s := openStore(t, locator(t))
	reserve(t, s, "a", 8*time.Hour, now, Reserved)
	reserve(t, s, "b", time.Minute, now, WaitForSlot)
	observe(t, s, Observation{SettledAt: now, Drained: true, Used: 7 * time.Hour}, true)
	reserve(t, s, "b", time.Hour+1, now.Add(23*time.Hour), WaitForBudget)
	reserve(t, s, "b", 8*time.Hour, now.Add(24*time.Hour), Reserved)
}

func TestReservationsAndUsageSurviveRestart(t *testing.T) {
	path := locator(t)
	s := openStore(t, path)
	reserve(t, s, "a", 8*time.Hour, now, Reserved)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openStore(t, path)
	reserve(t, s, "a", 8*time.Hour, now, AlreadyReserved)
	reserve(t, s, "b", time.Minute, now, WaitForSlot)
	observe(t, s, Observation{SettledAt: now, Drained: true, Used: time.Hour}, true)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openStore(t, path)
	reserve(t, s, "a", 8*time.Hour, now, AlreadySettled)
	reserve(t, s, "b", 8*time.Hour, now, WaitForBudget)
	reserve(t, s, "b", 7*time.Hour, now, Reserved)
}

func TestCrashedRunHeldUntilSettlementAndDrainExactlyOnce(t *testing.T) {
	path := locator(t)
	s := openStore(t, path)
	reserve(t, s, "a", time.Hour, now, Reserved)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openStore(t, path)
	later := now.Add(48 * time.Hour)
	keys, err := s.Pending(t.Context(), subject)
	if err != nil || len(keys) != 1 || keys[0] != "a" {
		t.Fatalf("pending %v: %v", keys, err)
	}
	observe(t, s, Observation{Drained: true}, false)
	observe(t, s, Observation{SettledAt: later}, false)
	reserve(t, s, "b", time.Minute, later, WaitForSlot)
	o := Observation{SettledAt: later, Drained: true, Used: time.Minute}
	observe(t, s, o, true)
	observe(t, s, o, false)
	keys, err = s.Pending(t.Context(), subject)
	if err != nil || len(keys) != 0 {
		t.Fatalf("pending %v: %v", keys, err)
	}
	reserve(t, s, "b", 480*time.Minute, later, WaitForBudget)
	reserve(t, s, "b", 479*time.Minute, later, Reserved)
}

func TestTimeoutReservedOncePerKeyAndEntity(t *testing.T) {
	s := openStore(t, locator(t))
	limits := Limits{Concurrent: 2, EngineTime: time.Hour}
	for _, tc := range []struct {
		ref     entity.Ref
		key     string
		timeout time.Duration
		want    Decision
	}{
		{subject, "a", 40 * time.Minute, Reserved},
		{subject, "a", 40 * time.Minute, AlreadyReserved},
		{entity.Ref{Kind: "other", ID: subject.ID}, "c", time.Hour, Reserved},
		{subject, "b", 21 * time.Minute, WaitForBudget},
		{subject, "b", 20 * time.Minute, Reserved},
	} {
		got, err := s.Reserve(t.Context(), tc.ref, tc.key, tc.timeout, now, limits)
		if err != nil || got != tc.want {
			t.Fatalf("%+v: got %q, %v", tc, got, err)
		}
	}
}

func TestIndependentWritersCannotOverbook(t *testing.T) {
	path := locator(t)
	stores := []*Store{openStore(t, path), openStore(t, path)}
	results := make(chan Decision, 2)
	for i, key := range []string{"a", "b"} {
		go func() {
			d, err := stores[i].Reserve(t.Context(), subject, key, time.Minute, now, Limits{})
			if err != nil {
				t.Error(err)
			}
			results <- d
		}()
	}
	counts := map[Decision]int{}
	for range 2 {
		counts[<-results]++
	}
	if counts[Reserved] != 1 || counts[WaitForSlot] != 1 {
		t.Fatal(counts)
	}
}
