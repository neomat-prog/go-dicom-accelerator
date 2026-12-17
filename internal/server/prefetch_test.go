package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/neomat-prog/go-dicom-gateway/dicomfetch"
	"github.com/neomat-prog/go-dicom-gateway/source"
)

func TestPrefetchManager_StartAllSeriesInBatches(t *testing.T) {
	src := newPrefetchTestSource("1.2.840.10001", 16, 2)
	fetcher := dicomfetch.New(src, dicomfetch.Options{MaxConcurrency: 4})
	manager := NewPrefetchManager(src, fetcher)
	var batchSizes []int
	manager.onBatchStart = func(batch int, series []source.SeriesInfo) {
		batchSizes = append(batchSizes, len(series))
	}

	job, err := manager.Start(context.Background(), "1.2.840.10001", PrefetchRequest{SeriesBatchSize: 6})
	if err != nil {
		t.Fatalf("Start returned error: %v", err)
	}

	got := waitForPrefetchStatus(t, manager, job.JobID, PrefetchStatusCompleted)

	if got.SeriesTotal != 16 {
		t.Fatalf("expected 16 total series, got %d", got.SeriesTotal)
	}
	if got.SeriesCompleted != 16 {
		t.Fatalf("expected 16 completed series, got %d", got.SeriesCompleted)
	}
	if got.InstancesTotal != 32 {
		t.Fatalf("expected 32 total instances, got %d", got.InstancesTotal)
	}
	if got.InstancesCompleted != 32 {
		t.Fatalf("expected 32 completed instances, got %d", got.InstancesCompleted)
	}
	if got.CurrentBatch != 3 {
		t.Fatalf("expected final batch 3 for 16 series with batch size 6, got %d", got.CurrentBatch)
	}
	assertInts(t, batchSizes, []int{6, 6, 4})
	if got.BytesLoaded == 0 {
		t.Fatalf("expected non-zero bytes loaded")
	}
	if src.callCount() != 32 {
		t.Fatalf("expected 32 source calls, got %d", src.callCount())
	}
}

func TestPrefetchManager_StartSelectedSeries(t *testing.T) {
	src := newPrefetchTestSource("1.2.840.10001", 6, 2)
	fetcher := dicomfetch.New(src, dicomfetch.Options{MaxConcurrency: 4})
	manager := NewPrefetchManager(src, fetcher)

	job, err := manager.Start(context.Background(), "1.2.840.10001", PrefetchRequest{
		SeriesInstanceUIDs: []string{"series-02", "series-04"},
		SeriesBatchSize:    6,
	})
	if err != nil {
		t.Fatalf("Start returned error: %v", err)
	}

	got := waitForPrefetchStatus(t, manager, job.JobID, PrefetchStatusCompleted)

	if got.SeriesTotal != 2 {
		t.Fatalf("expected 2 total series, got %d", got.SeriesTotal)
	}
	if got.InstancesTotal != 4 {
		t.Fatalf("expected 4 total instances, got %d", got.InstancesTotal)
	}

	calledSeries := src.calledSeriesUIDs()
	if len(calledSeries) != 2 || !calledSeries["series-02"] || !calledSeries["series-04"] {
		t.Fatalf("expected only selected series to be fetched, got %+v", calledSeries)
	}
}

func TestPrefetchRoutes_StartAndStatus(t *testing.T) {
	src := newPrefetchTestSource("1.2.840.10001", 2, 2)
	fetcher := dicomfetch.New(src, dicomfetch.Options{MaxConcurrency: 2})
	manager := NewPrefetchManager(src, fetcher)
	mux := NewAcceleratedMux(src, "test", mockProber{}, src, fetcher, manager)

	body := bytes.NewBufferString(`{"seriesBatchSize":6}`)
	req := httptest.NewRequest(http.MethodPost, "/studies/1.2.840.10001/prefetch", body)
	w := httptest.NewRecorder()

	mux.ServeHTTP(w, req)

	if w.Code != http.StatusAccepted {
		t.Fatalf("expected %d, got %d body=%q", http.StatusAccepted, w.Code, w.Body.String())
	}

	var started PrefetchStartResponse
	if err := json.NewDecoder(w.Body).Decode(&started); err != nil {
		t.Fatalf("decode start response: %v", err)
	}
	if started.JobID == "" {
		t.Fatalf("expected job id")
	}
	if started.StatusURL != "/prefetch/"+started.JobID {
		t.Fatalf("unexpected status url %q", started.StatusURL)
	}

	waitForPrefetchStatus(t, manager, started.JobID, PrefetchStatusCompleted)

	statusReq := httptest.NewRequest(http.MethodGet, "/prefetch/"+started.JobID, nil)
	statusW := httptest.NewRecorder()

	mux.ServeHTTP(statusW, statusReq)

	if statusW.Code != http.StatusOK {
		t.Fatalf("expected %d, got %d body=%q", http.StatusOK, statusW.Code, statusW.Body.String())
	}

	var status PrefetchJob
	if err := json.NewDecoder(statusW.Body).Decode(&status); err != nil {
		t.Fatalf("decode status response: %v", err)
	}
	if status.Status != PrefetchStatusCompleted {
		t.Fatalf("expected completed status, got %q", status.Status)
	}
}

func TestPrefetchRoutes_InvalidStudyAndUnknownJob(t *testing.T) {
	src := newPrefetchTestSource("1.2.840.10001", 1, 1)
	fetcher := dicomfetch.New(src, dicomfetch.Options{MaxConcurrency: 2})
	manager := NewPrefetchManager(src, fetcher)
	mux := NewAcceleratedMux(src, "test", mockProber{}, src, fetcher, manager)

	req := httptest.NewRequest(http.MethodPost, "/studies/1.2.840.99999/prefetch", strings.NewReader(`{}`))
	w := httptest.NewRecorder()

	mux.ServeHTTP(w, req)

	if w.Code != http.StatusNotFound {
		t.Fatalf("expected %d for missing study, got %d", http.StatusNotFound, w.Code)
	}

	statusReq := httptest.NewRequest(http.MethodGet, "/prefetch/missing-job", nil)
	statusW := httptest.NewRecorder()

	mux.ServeHTTP(statusW, statusReq)

	if statusW.Code != http.StatusNotFound {
		t.Fatalf("expected %d for unknown job, got %d", http.StatusNotFound, statusW.Code)
	}
}

func TestPrefetchManager_DeleteCancelsRunningJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &blockingSource{prefetchTestSource: newPrefetchTestSource("1.2.840.10001", 4, 2)}
		manager := NewPrefetchManager(src, dicomfetch.New(src, dicomfetch.Options{MaxConcurrency: 1, RequestTimeout: time.Minute}))
		batches := 0
		manager.onBatchStart = func(int, []source.SeriesInfo) { batches++ }

		reqCtx, endRequest := context.WithCancel(t.Context())
		job, err := manager.Start(reqCtx, "1.2.840.10001", PrefetchRequest{SeriesBatchSize: 1})
		if err != nil {
			t.Fatalf("Start returned error: %v", err)
		}
		endRequest()
		synctest.Wait()

		got, err := manager.Status(job.JobID)
		if err != nil {
			t.Fatalf("Status returned error: %v", err)
		}
		if got.Status != PrefetchStatusRunning {
			t.Fatalf("expected job to outlive its request, got status %q", got.Status)
		}

		if err := manager.Delete(job.JobID); err != nil {
			t.Fatalf("Delete returned error: %v", err)
		}
		synctest.Wait()

		if batches != 1 {
			t.Fatalf("expected no batches after cancellation, got %d total", batches)
		}
		if _, err := manager.Status(job.JobID); !source.IsKind(err, source.ErrorKindNotFound) {
			t.Fatalf("expected deleted job to be not found, got %v", err)
		}

		time.Sleep(2 * time.Minute) // let the in-flight download time out
	})
}

func TestPrefetchManager_SweepsExpiredJobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := newPrefetchTestSource("1.2.840.10001", 1, 1)
		manager := NewPrefetchManager(src, dicomfetch.New(src, dicomfetch.Options{}))
		start := func() string {
			t.Helper()
			job, err := manager.Start(t.Context(), "1.2.840.10001", PrefetchRequest{})
			if err != nil {
				t.Fatalf("Start returned error: %v", err)
			}
			synctest.Wait()
			return job.JobID
		}

		expired := start()
		time.Sleep(defaultJobTTL)
		recent := start()
		if _, err := manager.Status(expired); err != nil {
			t.Fatalf("expected job to be kept until its TTL passes, got %v", err)
		}

		time.Sleep(time.Second)
		start()
		if _, err := manager.Status(expired); !source.IsKind(err, source.ErrorKindNotFound) {
			t.Fatalf("expected expired job to be swept, got %v", err)
		}
		if _, err := manager.Status(recent); err != nil {
			t.Fatalf("expected recent job to be kept, got %v", err)
		}
	})
}

func TestInstanceRoute_RespondsBeforeNeighborsLoad(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base := newPrefetchTestSource("1.2.3", 1, 3)
		base.series[0].SeriesInstanceUID = "1.2.3.1"
		for i := range base.series[0].Instances {
			base.series[0].Instances[i].Ref.SOPInstanceUID = "1.2.3.1." + twoDigitNumber(i+10)
		}
		src := &blockingSource{prefetchTestSource: base, allowSOP: "1.2.3.1.10"}
		fetcher := dicomfetch.New(src, dicomfetch.Options{MaxConcurrency: 2, WindowAhead: 2, RequestTimeout: time.Minute})
		mux := NewAcceleratedMux(src, "test", mockProber{}, src, fetcher, NewPrefetchManager(src, fetcher))

		start := time.Now()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/studies/1.2.3/series/1.2.3.1/instances/1.2.3.1.10", nil))

		if w.Code != http.StatusOK || w.Body.String() != "1.2.3.1.10" {
			t.Fatalf("got %d body=%q", w.Code, w.Body.String())
		}
		if elapsed := time.Since(start); elapsed != 0 {
			t.Fatalf("response waited %s for neighbors", elapsed)
		}

		time.Sleep(2 * time.Minute) // let the blocked neighbors time out
	})
}

func TestStudiesRoute_StableOrder(t *testing.T) {
	src := newPrefetchTestSource("1.2.1", 0, 0)
	for _, studyUID := range []string{"1.2.3", "1.2.1", "1.2.5", "1.2.2", "1.2.4"} {
		src.series = append(src.series, newPrefetchTestSource(studyUID, 1, 1).series...)
	}

	for range 20 {
		w := httptest.NewRecorder()
		studiesHandler(src)(w, httptest.NewRequest(http.MethodGet, "/studies", nil))

		var studies []struct{ StudyInstanceUID string }
		if err := json.NewDecoder(w.Body).Decode(&studies); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(studies) != 5 {
			t.Fatalf("expected 5 studies, got %d", len(studies))
		}
		for i, study := range studies {
			if want := "1.2." + string(rune('1'+i)); study.StudyInstanceUID != want {
				t.Fatalf("study %d: got %q, want %q", i, study.StudyInstanceUID, want)
			}
		}
	}
}

type blockingSource struct {
	*prefetchTestSource
	allowSOP string
}

func (s *blockingSource) Instance(ctx context.Context, ref source.InstanceRef) (source.Response, error) {
	if ref.SOPInstanceUID == s.allowSOP {
		return s.prefetchTestSource.Instance(ctx, ref)
	}
	<-ctx.Done()
	return source.Response{}, ctx.Err()
}

type prefetchTestSource struct {
	mu     sync.Mutex
	series []source.SeriesInfo
	calls  []source.InstanceRef
}

func newPrefetchTestSource(studyUID string, seriesCount int, instancesPerSeries int) *prefetchTestSource {
	seriesList := make([]source.SeriesInfo, seriesCount)
	for seriesIndex := range seriesList {
		seriesUID := "series-" + twoDigitNumber(seriesIndex+1)
		instances := make([]source.InstanceInfo, instancesPerSeries)
		for instanceIndex := range instances {
			instances[instanceIndex] = source.InstanceInfo{
				Ref: source.InstanceRef{
					StudyInstanceUID:  studyUID,
					SeriesInstanceUID: seriesUID,
					SOPInstanceUID:    seriesUID + "-instance-" + twoDigitNumber(instanceIndex+1),
				},
				InstanceNumber:    instanceIndex + 1,
				HasInstanceNumber: true,
			}
		}

		seriesList[seriesIndex] = source.SeriesInfo{
			StudyInstanceUID:  studyUID,
			SeriesInstanceUID: seriesUID,
			Instances:         instances,
		}
	}

	return &prefetchTestSource{series: seriesList}
}

func (s *prefetchTestSource) StudyMetadata(ctx context.Context, studyUID string) (source.Metadata, error) {
	seriesList, err := s.StudySeries(ctx, studyUID)
	if err != nil {
		return source.Metadata{}, err
	}

	ref := seriesList[0].Instances[0].Ref
	return source.Metadata(ref), nil
}

func (s *prefetchTestSource) StudySeries(ctx context.Context, studyUID string) ([]source.SeriesInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var got []source.SeriesInfo
	for _, series := range s.series {
		if studyUID != "" && series.StudyInstanceUID != studyUID {
			continue
		}
		got = append(got, series)
	}

	if len(got) == 0 {
		return nil, source.Wrap(source.ErrorKindNotFound, io.ErrUnexpectedEOF)
	}
	return got, nil
}

func (s *prefetchTestSource) Instance(ctx context.Context, ref source.InstanceRef) (source.Response, error) {
	if err := ctx.Err(); err != nil {
		return source.Response{}, err
	}

	s.mu.Lock()
	s.calls = append(s.calls, ref)
	s.mu.Unlock()

	return source.Response{
		Body:          io.NopCloser(strings.NewReader(ref.SOPInstanceUID)),
		ContentType:   "application/dicom",
		ContentLength: int64(len(ref.SOPInstanceUID)),
		Filename:      ref.SOPInstanceUID + ".dcm",
	}, nil
}

func (s *prefetchTestSource) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func (s *prefetchTestSource) calledSeriesUIDs() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	got := make(map[string]bool)
	for _, ref := range s.calls {
		got[ref.SeriesInstanceUID] = true
	}
	return got
}

func waitForPrefetchStatus(t *testing.T, manager *PrefetchManager, jobID string, want PrefetchStatus) PrefetchJob {
	t.Helper()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		job, err := manager.Status(jobID)
		if err != nil {
			t.Fatalf("status returned error: %v", err)
		}
		if job.Status == want {
			return job
		}
		time.Sleep(time.Millisecond)
	}

	job, err := manager.Status(jobID)
	if err != nil {
		t.Fatalf("status returned error: %v", err)
	}
	t.Fatalf("expected status %q, got %q", want, job.Status)
	return PrefetchJob{}
}

func twoDigitNumber(n int) string {
	if n < 10 {
		return "0" + string(rune('0'+n))
	}
	return string(rune('0'+n/10)) + string(rune('0'+n%10))
}

func assertInts(t *testing.T, got []int, want []int) {
	t.Helper()

	if len(got) != len(want) {
		t.Fatalf("expected %d ints, got %d: %+v", len(want), len(got), got)
	}

	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("int %d: expected %d, got %d", i, want[i], got[i])
		}
	}
}

var (
	_ source.Source      = (*prefetchTestSource)(nil)
	_ source.StudyLister = (*prefetchTestSource)(nil)
)
