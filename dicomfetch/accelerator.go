package dicomfetch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/neomat-prog/go-dicom-gateway/source"
	"golang.org/x/sync/errgroup"
)

// maxWarmingWindows bounds how many windows warm in the background at once.
const maxWarmingWindows = 16

type Options struct {
	MaxConcurrency int
	BatchSize      int
	WindowAhead    int
	WindowBehind   int
	RequestTimeout time.Duration
	MaxCacheBytes  int64
}

type Fetcher struct {
	Source  source.Source
	Options Options

	cache   *instanceCache
	flights flightGroup
	warming errgroup.Group // background window warms, see FetchAndWarm
}

type FetchedInstance struct {
	Ref         source.InstanceRef
	ContentType string
	Filename    string
	Data        []byte
}

func DefaultOptions() Options {
	return Options{
		MaxConcurrency: 8,
		BatchSize:      32,
		WindowAhead:    16,
		WindowBehind:   4,
		RequestTimeout: 15 * time.Second,
	}
}

// Normalize clamps out-of-range options to usable values.
func (o Options) Normalize() Options {
	o.MaxConcurrency = max(o.MaxConcurrency, 1)
	o.BatchSize = max(o.BatchSize, 0)
	o.WindowAhead = max(o.WindowAhead, 0)
	o.WindowBehind = max(o.WindowBehind, 0)
	o.RequestTimeout = max(o.RequestTimeout, 0)
	o.MaxCacheBytes = max(o.MaxCacheBytes, 0)
	return o
}

func New(src source.Source, options Options) *Fetcher {
	opts := options.Normalize()
	f := &Fetcher{
		Source:  src,
		Options: opts,
		cache:   newInstanceCache(opts.MaxCacheBytes),
	}
	f.warming.SetLimit(maxWarmingWindows)
	return f
}

// CacheSize returns the number of cached instances.
func (f *Fetcher) CacheSize() int {
	if f == nil || f.cache == nil {
		return 0
	}
	return f.cache.size()
}

func (f *Fetcher) CacheBytes() int64 {
	if f == nil || f.cache == nil {
		return 0
	}
	return f.cache.bytes()
}

func (i FetchedInstance) Response() source.Response {
	return source.Response{
		Body:          io.NopCloser(bytes.NewReader(i.Data)),
		ContentType:   i.ContentType,
		ContentLength: int64(len(i.Data)),
		Filename:      i.Filename,
	}
}

// SelectWindow returns a copy of the refs around center, clamped to the bounds
// of refs.
//
// For example, with ten refs, center 4, behind 2 and ahead 3, it returns the
// refs at indexes 2 through 7.
func SelectWindow(refs []source.InstanceRef, center, behind, ahead int) ([]source.InstanceRef, error) {
	if len(refs) == 0 {
		return nil, errors.New("refs cannot be empty")
	}

	if center < 0 || center >= len(refs) {
		return nil, fmt.Errorf("center index %d out of range [0,%d)", center, len(refs))
	}

	if behind < 0 {
		return nil, errors.New("behind cannot be negative")
	}

	if ahead < 0 {
		return nil, errors.New("ahead cannot be negative")
	}

	start := max(center-behind, 0)
	end := min(center+ahead+1, len(refs))

	return slices.Clone(refs[start:end]), nil
}

// FetchInstance returns one instance from the cache or the source. Concurrent
// calls for the same instance share a single download.
func (f *Fetcher) FetchInstance(ctx context.Context, ref source.InstanceRef) (FetchedInstance, error) {
	if f == nil {
		return FetchedInstance{}, errors.New("fetcher cannot be nil")
	}

	if f.Source == nil {
		return FetchedInstance{}, errors.New("fetcher source cannot be nil")
	}

	if got, ok := f.cache.get(ref); ok {
		slog.InfoContext(ctx, "dicomfetch: cache hit", "sop", ref.SOPInstanceUID, "bytes", len(got.Data))
		return got, nil
	}

	return f.flights.do(ctx, ref, func(ctx context.Context) (FetchedInstance, error) {
		return f.download(ctx, ref)
	})
}

// download reads one instance from the source and caches it.
func (f *Fetcher) download(ctx context.Context, ref source.InstanceRef) (FetchedInstance, error) {
	// Another download may have finished after the caller checked the cache.
	if got, ok := f.cache.get(ref); ok {
		return got, nil
	}

	if f.Options.RequestTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, f.Options.RequestTimeout)
		defer cancel()
	}

	slog.InfoContext(ctx, "dicomfetch: cache miss", "sop", ref.SOPInstanceUID)

	resp, err := f.Source.Instance(ctx, ref)
	if err != nil {
		return FetchedInstance{}, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return FetchedInstance{}, err
	}

	got := FetchedInstance{
		Ref:         ref,
		ContentType: resp.ContentType,
		Filename:    resp.Filename,
		Data:        data,
	}

	f.cache.put(got)
	slog.InfoContext(ctx, "dicomfetch: fetched", "sop", ref.SOPInstanceUID, "bytes", len(got.Data))
	return got, nil
}

// FetchAndWarm returns the instance at center as soon as it is available, then
// warms the rest of its window in the background. Failures while warming are
// logged and do not affect the result. Warming outlives ctx, and is skipped
// when too many windows are already in progress.
func (f *Fetcher) FetchAndWarm(ctx context.Context, refs []source.InstanceRef, center int) (FetchedInstance, error) {
	if f == nil {
		return FetchedInstance{}, errors.New("dicomfetch: nil fetcher")
	}

	window, err := SelectWindow(refs, center, f.Options.WindowBehind, f.Options.WindowAhead)
	if err != nil {
		return FetchedInstance{}, err
	}

	requested := refs[center]
	instance, err := f.FetchInstance(ctx, requested)
	if err != nil {
		return FetchedInstance{}, err
	}

	neighbors := slices.DeleteFunc(window, func(ref source.InstanceRef) bool { return ref == requested })
	warmCtx := context.WithoutCancel(ctx)
	started := f.warming.TryGo(func() error {
		if _, _, err := f.WarmSeries(warmCtx, neighbors); err != nil {
			slog.WarnContext(warmCtx, "dicomfetch: warm window", "sop", requested.SOPInstanceUID, "error", err)
		}
		return nil
	})
	if !started {
		slog.WarnContext(ctx, "dicomfetch: warm window skipped, too many in progress", "sop", requested.SOPInstanceUID)
	}

	return instance, nil
}

// FetchWindow fetches the window around center and returns all of it. It fails
// if any instance fails. Use FetchAndWarm when only the center is needed now.
func (f *Fetcher) FetchWindow(ctx context.Context, refs []source.InstanceRef, center int) ([]FetchedInstance, error) {
	if f == nil {
		return nil, errors.New("dicomfetch: nil fetcher")
	}

	window, err := SelectWindow(refs, center, f.Options.WindowBehind, f.Options.WindowAhead)
	if err != nil {
		return nil, err
	}

	slog.InfoContext(ctx, "dicomfetch: fetch window",
		"center", center,
		"window", len(window),
		"behind", f.Options.WindowBehind,
		"ahead", f.Options.WindowAhead,
		"concurrency", f.Options.MaxConcurrency,
	)

	return f.fetchRefs(ctx, window, "window")
}

func (f *Fetcher) FetchSeries(ctx context.Context, refs []source.InstanceRef) ([]FetchedInstance, error) {
	if f == nil {
		return nil, errors.New("dicomfetch: nil fetcher")
	}

	if len(refs) == 0 {
		return []FetchedInstance{}, nil
	}

	slog.InfoContext(ctx, "dicomfetch: fetch series",
		"series", refs[0].SeriesInstanceUID,
		"instances", len(refs),
		"concurrency", f.Options.MaxConcurrency,
	)

	return f.fetchRefs(ctx, refs, "series")
}

// WarmSeries fetches refs into cache and returns loaded bytes and completed
// instance count. Individual failures do not stop the remaining fetches; they
// are joined into the returned error. Canceling ctx stops scheduling new ones.
func (f *Fetcher) WarmSeries(ctx context.Context, refs []source.InstanceRef) (int64, int, error) {
	if f == nil {
		return 0, 0, errors.New("dicomfetch: nil fetcher")
	}

	var (
		g           errgroup.Group
		mu          sync.Mutex
		errs        []error
		bytesLoaded int64
		completed   int
	)
	g.SetLimit(f.Options.MaxConcurrency)

	var stopped error
	for _, ref := range refs {
		if stopped = ctx.Err(); stopped != nil {
			break
		}
		g.Go(func() error {
			instance, err := f.FetchInstance(ctx, ref)

			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, fmt.Errorf("warm instance %q: %w", ref.SOPInstanceUID, err))
				return nil // keep warming the rest
			}
			bytesLoaded += int64(len(instance.Data))
			completed++
			return nil
		})
	}
	_ = g.Wait() // failures are collected in errs

	return bytesLoaded, completed, errors.Join(append(errs, stopped)...)
}

// ReadAllAndClose reads resp.Body and always closes it.
func ReadAllAndClose(resp source.Response) ([]byte, error) {
	if resp.Body == nil {
		return nil, errors.New("dicomfetch: response body is nil")
	}
	defer resp.Body.Close()

	return io.ReadAll(resp.Body)
}

// fetchRefs fetches refs concurrently, preserving order. The first failure
// cancels the remaining fetches and is returned.
func (f *Fetcher) fetchRefs(ctx context.Context, refs []source.InstanceRef, label string) ([]FetchedInstance, error) {
	instances := make([]FetchedInstance, len(refs))

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(f.Options.MaxConcurrency)

	for i, ref := range refs {
		if gctx.Err() != nil {
			break
		}
		g.Go(func() error {
			slog.InfoContext(gctx, "dicomfetch: fetch start", "label", label, "index", i, "sop", ref.SOPInstanceUID)

			instance, err := f.FetchInstance(gctx, ref)
			if err != nil {
				return fmt.Errorf("fetch instance %q: %w", ref.SOPInstanceUID, err)
			}

			slog.InfoContext(gctx, "dicomfetch: fetch done", "label", label, "index", i, "sop", ref.SOPInstanceUID, "bytes", len(instance.Data))
			instances[i] = instance
			return nil
		})
	}

	if err := g.Wait(); err != nil {
		return nil, err
	}
	// The loop may have stopped early because the caller's context ended.
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return instances, nil
}
