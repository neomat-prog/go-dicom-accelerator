package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/neomat-prog/go-dicom-gateway/dicomfetch"
	"github.com/neomat-prog/go-dicom-gateway/internal/config"
	"github.com/neomat-prog/go-dicom-gateway/internal/server"
	"github.com/neomat-prog/go-dicom-gateway/source"
	gcssource "github.com/neomat-prog/go-dicom-gateway/source/gcs"
)

// build version placeholder
var version = "dev"

const (
	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 15 * time.Second
)

func main() {
	if err := run(); err != nil {
		slog.Error("go-dicom-gateway stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	slog.Info("go-dicom-gateway", "version", version)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load(".env")
	if err != nil {
		return err
	}

	src, lister, prober, err := buildSource(cfg)
	if err != nil {
		return err
	}

	fetcher := dicomfetch.New(src, dicomfetch.Options{
		MaxConcurrency: cfg.MaxConcurrency,
		WindowBehind:   cfg.WindowBehind,
		WindowAhead:    cfg.WindowAhead,
		RequestTimeout: cfg.RequestTimeout,
		MaxCacheBytes:  cfg.MaxCacheBytes,
	})

	if cfg.RunSmokeTest {
		if err := runAcceleratorSmokeTest(ctx, lister, fetcher); err != nil {
			return fmt.Errorf("smoke test: %w", err)
		}
	}

	prefetcher := server.NewPrefetchManager(lister, fetcher)

	httpServer := &http.Server{
		Addr:              cfg.ServerAddr,
		Handler:           server.NewAcceleratedMux(src, cfg.SourceType, prober, lister, fetcher, prefetcher),
		ReadHeaderTimeout: readHeaderTimeout,
	}
	// questionable ( regarding my pattern ) leave for now, check later
	serveErr := make(chan error, 1)
	go func() {
		slog.Info("starting server", "addr", cfg.ServerAddr)
		serveErr <- httpServer.ListenAndServe()
	}()

	select {
	case err := <-serveErr:
		return err
	case <-ctx.Done():
	}
	stop()

	slog.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	return httpServer.Shutdown(shutdownCtx)
}

// buildSource creates the configured backend and returns the interfaces needed
// by the HTTP gateway.
func buildSource(cfg config.Config) (source.Source, source.StudyLister, source.Prober, error) {
	switch cfg.SourceType {
	case "gcs":
		ctx := context.Background()
		src, err := gcssource.New(ctx, cfg.GCSBucket, cfg.GCSPrefix)
		if err != nil {
			return nil, nil, nil, err
		}
		return src, src, src, nil
	default:
		return nil, nil, nil, fmt.Errorf("unsupported source type %q", cfg.SourceType)
	}
}

// runAcceleratorSmokeTest fetches a representative window to verify discovery
// and accelerator wiring at startup.
func runAcceleratorSmokeTest(ctx context.Context, lister source.StudyLister, fetcher *dicomfetch.Fetcher) error {
	seriesList, err := lister.StudySeries(ctx, "")
	if err != nil {
		return err
	}

	if len(seriesList) == 0 {
		return errors.New("no series found")
	}

	largest := slices.MaxFunc(seriesList, func(a, b source.SeriesInfo) int {
		return cmp.Compare(len(a.Instances), len(b.Instances))
	})

	instances := largest.Instances

	refs := make([]source.InstanceRef, len(instances))
	for i, info := range instances {
		refs[i] = info.Ref
	}

	center := len(refs) / 2

	window, err := fetcher.FetchWindow(ctx, refs, center)
	if err != nil {
		return err
	}

	totalBytes := 0
	for _, instance := range window {
		totalBytes += len(instance.Data)
	}

	slog.Info("study discovery", "series", len(seriesList), "largest", largest.SeriesInstanceUID, "instances", len(instances))
	slog.Info("accelerator smoke test", "center", center, "sop", refs[center].SOPInstanceUID, "window", len(window), "bytes", totalBytes)

	return nil
}
