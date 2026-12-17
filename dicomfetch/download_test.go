package dicomfetch

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/neomat-prog/go-dicom-gateway/source"
)

type slowNeighborSource struct {
	trackingSource
	fastSOP string
	delay   time.Duration
}

func (s *slowNeighborSource) Instance(ctx context.Context, ref source.InstanceRef) (source.Response, error) {
	if ref.SOPInstanceUID != s.fastSOP {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			return source.Response{}, ctx.Err()
		}
	}
	return s.trackingSource.Instance(ctx, ref)
}

func TestFetchInstance_SharesDownload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &slowNeighborSource{delay: time.Minute}
		fetcher := New(src, Options{})
		ref := testRefs(1)[0]

		leaving, leave := context.WithCancel(t.Context())
		errs := make(chan error, 2)
		go func() {
			_, err := fetcher.FetchInstance(leaving, ref)
			errs <- err
		}()
		synctest.Wait()
		go func() {
			_, err := fetcher.FetchInstance(t.Context(), ref)
			errs <- err
		}()
		synctest.Wait()

		leave()
		if err := <-errs; !errors.Is(err, context.Canceled) {
			t.Fatalf("leaving caller: expected context.Canceled, got %v", err)
		}
		if err := <-errs; err != nil {
			t.Fatalf("remaining caller: %v", err)
		}
		if src.callCount() != 1 {
			t.Fatalf("expected 1 download, got %d", src.callCount())
		}
	})
}

func TestFetchInstance_AbandonedDownloadTimesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &slowNeighborSource{delay: time.Hour}
		fetcher := New(src, Options{RequestTimeout: time.Minute})
		ref := testRefs(1)[0]

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		start := time.Now()
		if _, err := fetcher.FetchInstance(ctx, ref); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected deadline exceeded, got %v", err)
		}
		if elapsed := time.Since(start); elapsed != time.Second {
			t.Fatalf("caller waited %s past its own deadline", elapsed)
		}

		time.Sleep(2 * time.Minute)
		start = time.Now()
		if _, err := fetcher.FetchInstance(t.Context(), ref); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected retry to time out, got %v", err)
		}
		if elapsed := time.Since(start); elapsed != time.Minute {
			t.Fatalf("expected retry to start a new download, returned after %s", elapsed)
		}
	})
}
