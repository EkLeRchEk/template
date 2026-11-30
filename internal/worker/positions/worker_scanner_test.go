package positions

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/EkLeRchEk/template/internal/model"
)

type scannerTestTicker struct {
	ticks chan time.Time
}

func (t *scannerTestTicker) C() <-chan time.Time {
	return t.ticks
}

func (t *scannerTestTicker) Stop() {}

type scannerTestRepository struct {
	trip model.StaleTrip
}

func (r scannerTestRepository) ListStaleTrips(
	_ context.Context,
	_ time.Duration,
) ([]model.StaleTrip, error) {
	return []model.StaleTrip{r.trip}, nil
}

func TestScannerTwoTicksEnqueueOnlyOnce(t *testing.T) {
	previous := otel.GetMeterProvider()
	reader := metric.NewManualReader()
	provider := metric.NewMeterProvider(metric.WithReader(reader))
	otel.SetMeterProvider(provider)

	t.Cleanup(func() {
		otel.SetMeterProvider(previous)
		_ = provider.Shutdown(context.Background())
	})

	ticker := &scannerTestTicker{
		ticks: make(chan time.Time),
	}

	tickerReady := make(chan struct{})

	push := &blockingPush{
		started: make(chan string, 3),
		release: make(chan struct{}),
	}

	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			close(push.release)
		})
	}

	worker := New(
		scannerTestRepository{
			trip: lifecycleTrip(testTripID2),
		},
		push,
		Config{
			CheckInterval:      time.Hour,
			StaleAfter:         time.Minute,
			Workers:            1,
			QueueSize:          3,
			PushRequestTimeout: 5 * time.Second,
		},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		WithTickerFactory(func(time.Duration) Ticker {
			close(tickerReady)
			return ticker
		}),
	)

	t.Cleanup(func() {
		release()
		ctx, cancel := context.WithTimeout(
			context.Background(),
			3*time.Second,
		)
		defer cancel()

		if err := worker.Stop(ctx); err != nil {
			t.Errorf("stop worker: %v", err)
		}
	})

	// Занимаем единственный воркер первой задачей.
	if got := worker.enqueue(task{
		trip: lifecycleTrip(testTripID),
	}); got != enqueueResultQueued {
		t.Fatalf("enqueue blocker: %s", got)
	}

	worker.Start(context.Background())

	select {
	case <-tickerReady:
	case <-time.After(2 * time.Second):
		t.Fatal("scanner ticker was not initialized")
	}

	if id := waitStarted(t, push.started); id != testTripID {
		t.Fatalf("started trip = %s, want %s", id, testTripID)
	}

	// Дважды запускаем сканирование управляемым тикером.
	for i := 0; i < 2; i++ {
		select {
		case ticker.ticks <- time.Now():
		case <-time.After(2 * time.Second):
			t.Fatal("scanner did not receive tick")
		}
	}

	// Дожидаемся метрики duplicate после второго сканирования.
	deadline := time.Now().Add(2 * time.Second)

	for scannerDuplicateCount(t, reader) < 1 {
		if time.Now().After(deadline) {
			t.Fatal("scanner did not report duplicate")
		}

		time.Sleep(5 * time.Millisecond)
	}

	worker.mu.Lock()
	nextToken := worker.nextToken
	queuedToken, exists := worker.queued[testTripID2]
	worker.mu.Unlock()

	if !exists || queuedToken == 0 {
		t.Fatal("stale trip was not queued")
	}

	// Один токен у блокирующей задачи, второй у устаревшей.
	// Повторное сканирование не должно создавать третий.
	if nextToken != 2 {
		t.Fatalf("created %d tokens, want 2", nextToken)
	}

	if got := len(worker.queue); got != 1 {
		t.Fatalf("pending queue length = %d, want 1", got)
	}

	// Освобождаем воркер и убеждаемся, что вторая задача
	// действительно обработана.
	release()

	if id := waitStarted(t, push.started); id != testTripID2 {
		t.Fatalf("processed trip = %s, want %s", id, testTripID2)
	}

	stopLifecycleWorker(t, worker)
}

func scannerDuplicateCount(
	t *testing.T,
	reader *metric.ManualReader,
) int64 {
	t.Helper()

	var data metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &data); err != nil {
		t.Fatalf("collect metrics: %v", err)
	}

	var count int64

	for _, scope := range data.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "tripgo.stale_checks" {
				continue
			}

			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatal("unexpected stale checks metric type")
			}

			for _, point := range sum.DataPoints {
				value, ok := point.Attributes.Value("result")
				if ok && value.AsString() == "duplicate" {
					count += point.Value
				}
			}
		}
	}

	return count
}
