package positions

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type panicThenSuccessPush struct {
	calls     atomic.Int32
	completed chan string
}

func (p *panicThenSuccessPush) SendPositionRequest(
	ctx context.Context,
	_ string,
	tripID string,
) error {
	if p.calls.Add(1) == 1 {
		panic("simulated push panic")
	}

	select {
	case p.completed <- tripID:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *panicThenSuccessPush) Close() {}

func TestWorkerRecoversAndProcessesNextTask(t *testing.T) {
	push := &panicThenSuccessPush{
		completed: make(chan string, 1),
	}

	var logs bytes.Buffer

	worker := New(
		lifecycleRepository{},
		push,
		Config{
			CheckInterval:      time.Hour,
			StaleAfter:         time.Minute,
			Workers:            1,
			QueueSize:          2,
			PushRequestTimeout: 5 * time.Second,
		},
		slog.New(slog.NewTextHandler(&logs, nil)),
	)

	for _, id := range []string{testTripID, testTripID2} {
		if result := worker.enqueue(task{
			trip: lifecycleTrip(id),
		}); result != enqueueResultQueued {
			t.Fatalf("enqueue %s: %s", id, result)
		}
	}

	worker.Start(context.Background())

	select {
	case tripID := <-push.completed:
		if tripID != testTripID2 {
			t.Fatalf("completed trip = %s, want %s",
				tripID, testTripID2)
		}

	case <-time.After(2 * time.Second):
		t.Fatal("worker stopped after panic")
	}

	ctx, cancel := context.WithTimeout(
		context.Background(),
		3*time.Second,
	)
	defer cancel()

	if err := worker.Stop(ctx); err != nil {
		t.Fatalf("worker stop: %v", err)
	}

	worker.mu.Lock()
	queued := len(worker.queued)
	inFlight := len(worker.inFlight)
	worker.mu.Unlock()

	if queued != 0 || inFlight != 0 {
		t.Fatalf(
			"tasks leaked: queued=%d inFlight=%d",
			queued, inFlight,
		)
	}

	if push.calls.Load() != 2 {
		t.Fatalf("push calls = %d, want 2", push.calls.Load())
	}

	output := logs.String()

	if !strings.Contains(output, "simulated push panic") {
		t.Fatalf("panic not logged: %s", output)
	}

	if !strings.Contains(output, "stack=") {
		t.Fatalf("panic stack trace missing: %s", output)
	}
}
