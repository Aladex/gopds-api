// Package conversiontest holds the site's conversion gate still, for tests
// of what its callers answer while every conversion is spoken for, or of
// who leaves its queue.
//
// It swaps the gate the conversions go through for one of its own and takes
// its places, so the code under test meets a full gate without converting
// anything. The real gate is put back, and its places released,
// when the test ends.
package conversiontest

import (
	"context"
	"sync"
	"testing"
	"time"

	"gopds-api/utils"
)

// settled is how long to wait for the place to be taken.
const settled = 5 * time.Second

// HoldDefault takes every place of the site's conversion gate until release
// is called, which the test's cleanup also does.
func HoldDefault(t testing.TB) (release func()) {
	t.Helper()
	_, release = FullDefault(t, 1, 0)
	return release
}

// FullDefault replaces the site's conversion gate with one of running places
// and waiting places, every running place taken and held until release is
// called (which the test's cleanup also does), and hands the gate back for
// the test to watch: Waiting says who is queued, Running who converts.
func FullDefault(t testing.TB, running, waiting int) (gate *utils.ConversionGate, release func()) {
	t.Helper()

	gate = utils.NewConversionGate(running, waiting, time.Minute)
	previous := utils.DefaultConversionGate
	utils.DefaultConversionGate = gate
	t.Cleanup(func() { utils.DefaultConversionGate = previous })

	unhold := make(chan struct{})
	var held sync.WaitGroup
	for range running {
		held.Add(1)
		go func() {
			defer held.Done()
			_ = gate.Do(context.Background(), func(context.Context) error {
				<-unhold
				return nil
			})
		}()
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			close(unhold)
			held.Wait()
		})
	}
	t.Cleanup(release)

	deadline := time.Now().Add(settled)
	for gate.Running() != running {
		if time.Now().After(deadline) {
			t.Fatal("the gate's places were never taken")
		}
		time.Sleep(time.Millisecond)
	}
	return gate, release
}
