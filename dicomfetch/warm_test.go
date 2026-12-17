package dicomfetch

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestFetchAndWarm_DoesNotWaitForNeighbors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &slowNeighborSource{fastSOP: "instance-04", delay: time.Minute}
		fetcher := New(src, Options{MaxConcurrency: 4, WindowBehind: 1, WindowAhead: 2})

		ctx, cancel := context.WithCancel(t.Context())
		start := time.Now()
		got, err := fetcher.FetchAndWarm(ctx, testRefs(10), 4)
		if err != nil {
			t.Fatalf("FetchAndWarm returned error: %v", err)
		}
		if elapsed := time.Since(start); elapsed != 0 {
			t.Fatalf("expected no wait for neighbors, waited %s", elapsed)
		}
		if got.Ref.SOPInstanceUID != "instance-04" {
			t.Fatalf("got %q, want instance-04", got.Ref.SOPInstanceUID)
		}

		cancel() // warming must survive the end of the request
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if size := fetcher.CacheSize(); size != 4 {
			t.Fatalf("expected the whole window of 4 cached, got %d", size)
		}
	})
}

func TestFetchAndWarm_IgnoresNeighborFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &failingSource{failSOP: "instance-01"}
		fetcher := New(src, Options{MaxConcurrency: 2, WindowBehind: 1, WindowAhead: 1})

		if _, err := fetcher.FetchAndWarm(t.Context(), testRefs(3), 0); err != nil {
			t.Fatalf("neighbor failure leaked into result: %v", err)
		}
		if _, err := fetcher.FetchAndWarm(t.Context(), testRefs(3), 1); !errors.Is(err, errFetch) {
			t.Fatalf("expected the requested instance's error, got %v", err)
		}
		synctest.Wait()
	})
}
