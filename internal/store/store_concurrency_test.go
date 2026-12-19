package store_test

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cuongnt02/link-shortener/internal/store"
)

// Concurrency part of the store contract: many goroutines use one store at
// the same time, the way concurrent HTTP requests do in the real server.
// runStoreContract runs these for every store.
//
// Run them with the race detector:
//
//	go test -race -count=1 ./internal/store/

const goroutines = 100

func runConcurrencyContract(t *testing.T, newStore storeFactory) {
	t.Run("Saves", func(t *testing.T) { testConcurrentSaves(t, newStore(t)) })
	t.Run("SaveAndGet", func(t *testing.T) { testConcurrentSaveAndGet(t, newStore(t)) })
	t.Run("DuplicateSave", func(t *testing.T) { testConcurrentDuplicateSave(t, newStore(t)) })
	t.Run("Increments", func(t *testing.T) { testConcurrentIncrements(t, newStore(t)) })
}

// testConcurrentSaves checks that saves from many goroutines at once are
// all kept.
func testConcurrentSaves(t *testing.T, s linkStore) {
	start := make(chan struct{})
	var wg sync.WaitGroup

	for i := range goroutines {
		wg.Go(func() {
			<-start // wait, so all goroutines begin at the same moment
			code := fmt.Sprintf("code%d", i)
			if err := s.Save(t.Context(), newLink(code, "https://example.com/"+code)); err != nil {
				t.Errorf("Save(%q) returned error: %v", code, err)
			}
		})
	}
	close(start)
	wg.Wait()

	for i := range goroutines {
		code := fmt.Sprintf("code%d", i)
		assertURL(t, s, code, "https://example.com/"+code)
	}
}

// testConcurrentSaveAndGet checks that readers and writers can use the
// store at the same time.
func testConcurrentSaveAndGet(t *testing.T, s linkStore) {
	mustSave(t, s, newLink("existing", "https://example.com/existing"))
	start := make(chan struct{})
	var wg sync.WaitGroup

	for i := range goroutines {
		// writer: adds a new code
		wg.Go(func() {
			<-start
			code := fmt.Sprintf("new%d", i)
			if err := s.Save(t.Context(), newLink(code, "https://example.com/"+code)); err != nil {
				t.Errorf("Save(%q) returned error: %v", code, err)
			}
		})
		// reader: reads a code that exists the whole time
		wg.Go(func() {
			<-start
			got, err := s.Get(t.Context(), "existing")
			if err != nil || got.URL != "https://example.com/existing" {
				t.Errorf("Get(%q) = %+v, %v; want url %q, nil", "existing", got, err, "https://example.com/existing")
			}
		})
	}
	close(start)
	wg.Wait()
}

// testConcurrentDuplicateSave has many goroutines race to save the same
// code. Exactly one may win; every other one must get ErrCodeExists.
//
// This catches a subtle bug: if "is the code taken?" and "save it" are
// two separate steps, two goroutines can both see "not taken" and both
// save. For a database, that means checking with a SELECT and then doing
// an INSERT is not safe: the database itself must reject the duplicate.
func testConcurrentDuplicateSave(t *testing.T, s linkStore) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	var wins atomic.Int64
	var winnerURL atomic.Value

	for i := range goroutines {
		wg.Go(func() {
			<-start
			url := fmt.Sprintf("https://example.com/%d", i)
			err := s.Save(t.Context(), newLink("same", url))
			switch {
			case err == nil:
				wins.Add(1)
				winnerURL.Store(url)
			case errors.Is(err, store.ErrCodeExists):
				// expected for every goroutine but one
			default:
				t.Errorf("Save returned unexpected error: %v", err)
			}
		})
	}
	close(start)
	wg.Wait()

	if got := wins.Load(); got != 1 {
		t.Fatalf("%d goroutines saved code %q, want exactly 1", got, "same")
	}
	// The stored url must be the winner's, not one written by a "loser".
	assertURL(t, s, "same", winnerURL.Load().(string))
}

// testConcurrentIncrements counts 100 clicks at once on one link, while
// other goroutines read it. Every click must be counted.
//
// This catches the "read, add one, write back" bug: two goroutines both
// read 41, both write 42, and one click is lost. The increment has to
// happen in one step, inside the store's lock or inside the database.
func testConcurrentIncrements(t *testing.T, s linkStore) {
	mustSave(t, s, newLink("viral", "https://example.com/viral"))
	start := make(chan struct{})
	var wg sync.WaitGroup

	for range goroutines {
		wg.Go(func() {
			<-start
			if err := s.IncrementClicks(t.Context(), "viral"); err != nil {
				t.Errorf("IncrementClicks returned error: %v", err)
			}
		})
		wg.Go(func() {
			<-start
			if _, err := s.Get(t.Context(), "viral"); err != nil {
				t.Errorf("Get returned error: %v", err)
			}
		})
	}
	close(start)
	wg.Wait()

	if got := mustGet(t, s, "viral").Clicks; got != goroutines {
		t.Errorf("Clicks = %d after %d concurrent increments, want %d", got, goroutines, goroutines)
	}
}
