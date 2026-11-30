package positions

import (
	"context"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestWorkerMetricsActiveAndQueuedCancellation(t *testing.T) {
	previous := otel.GetMeterProvider()
	reader := metric.NewManualReader()
	provider := metric.NewMeterProvider(metric.WithReader(reader))
	otel.SetMeterProvider(provider)

	t.Cleanup(func() {
		otel.SetMeterProvider(previous)
		_ = provider.Shutdown(context.Background())
	})

	push := &blockingPush{
		started: make(chan string, 2),
		release: make(chan struct{}),
	}

	worker := newLifecycleWorker(push, 1, 3)

	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			close(push.release)
		})
	}

	t.Cleanup(func() {
		release()

		ctx, cancel := context.WithTimeout(
			context.Background(),
			3*time.Second,
		)
		defer cancel()

		if err := worker.Stop(ctx); err != nil {
			t.Errorf("cleanup worker: %v", err)
		}
	})

	// Добавляем обе задачи до запуска воркера.
	// Так результат не зависит от планировщика горутин.
	for _, id := range []string{testTripID, testTripID2} {
		if result := worker.enqueue(task{
			trip: lifecycleTrip(id),
		}); result != enqueueResultQueued {
			t.Fatalf("enqueue %s: %s", id, result)
		}
	}

	// Первая задача остаётся в очереди, но уже отменена.
	worker.Cancel(testTripID)

	worker.Start(context.Background())

	// Вторая задача должна действительно начать выполняться.
	startedID := waitStarted(t, push.started)
	if startedID != testTripID2 {
		t.Fatalf("started trip = %s, want %s",
			startedID, testTripID2)
	}

	// Пока Push блокируется, работает ровно один воркер.
	checkActiveMetric(t, reader, 1)

	// Разрешаем завершить Push-запрос.
	release()
	stopLifecycleWorker(t, worker)

	// После обработки очереди активных воркеров нет.
	checkActiveMetric(t, reader, 0)

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect metrics: %v", err)
	}

	foundCancelledRequest := false
	foundCancelledDuration := false
	foundSuccessDuration := false

	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			switch m.Name {
			case "tripgo.position_requests":
				sum, ok := m.Data.(metricdata.Sum[int64])
				if !ok {
					t.Fatal("unexpected requests metric type")
				}

				for _, dp := range sum.DataPoints {
					value, ok := dp.Attributes.Value("result")
					if ok &&
						value.AsString() == "cancelled" &&
						dp.Value >= 1 {
						foundCancelledRequest = true
					}
				}

			case "tripgo.position_requests.duration":
				hist, ok := m.Data.(metricdata.Histogram[float64])
				if !ok {
					t.Fatal("unexpected duration metric type")
				}

				for _, dp := range hist.DataPoints {
					value, ok := dp.Attributes.Value("result")
					if !ok || dp.Count == 0 {
						continue
					}

					switch value.AsString() {
					case "cancelled":
						foundCancelledDuration = true
					case "success":
						foundSuccessDuration = true
					}
				}
			}
		}
	}

	if !foundCancelledRequest {
		t.Error("cancelled request counter not found")
	}

	if !foundCancelledDuration {
		t.Error("cancelled duration histogram not found")
	}

	if !foundSuccessDuration {
		t.Error("success duration histogram not found")
	}
}

func checkActiveMetric(
	t *testing.T,
	reader *metric.ManualReader,
	want int64,
) {
	t.Helper()

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect metrics: %v", err)
	}

	var got int64

	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "tripgo.position_requests.workers.active" {
				continue
			}

			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatal("unexpected active workers metric type")
			}

			for _, dp := range sum.DataPoints {
				got += dp.Value
			}
		}
	}

	// Если метрика ещё не публиковалась, её значение равно 0.
	if got != want {
		t.Fatalf("active workers = %d, want %d", got, want)
	}
}
