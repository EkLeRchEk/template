package create

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/EkLeRchEk/template/internal/model"
	createuc "github.com/EkLeRchEk/template/internal/usecase/trip/positions/create"
)

type timestampTestUsecase struct {
	calls int
}

func (u *timestampTestUsecase) Execute(
	_ context.Context,
	input createuc.Input,
) (model.TripPosition, error) {
	u.calls++

	return model.TripPosition{
		ID:         1,
		TripID:     input.TripID,
		Latitude:   input.Latitude,
		Longitude:  input.Longitude,
		RecordedAt: input.RecordedAt,
	}, nil
}

func TestRecordedAtFutureValidation(t *testing.T) {
	tests := []struct {
		name       string
		offset     time.Duration
		wantStatus int
		wantCalls  int
	}{
		{
			name:       "30 seconds in future accepted",
			offset:     30 * time.Second,
			wantStatus: http.StatusCreated,
			wantCalls:  1,
		},
		{
			name:       "2 minutes in future rejected",
			offset:     2 * time.Minute,
			wantStatus: http.StatusBadRequest,
			wantCalls:  0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			uc := &timestampTestUsecase{}
			handler := New(uc)

			body, err := json.Marshal(map[string]any{
				"coordinates": map[string]float64{
					"latitude":  55.7558,
					"longitude": 37.6173,
				},
				"recorded_at": time.Now().Add(tt.offset).UTC(),
			})
			if err != nil {
				t.Fatal(err)
			}

			request := httptest.NewRequest(
				http.MethodPost,
				"/api/v1/trips/positions",
				bytes.NewReader(body),
			)
			request.Header.Set("Content-Type", "application/json")

			response := httptest.NewRecorder()
			handler.Handle(response, request, uuid.New())

			if response.Code != tt.wantStatus {
				t.Fatalf(
					"status = %d, want %d; body = %s",
					response.Code,
					tt.wantStatus,
					response.Body.String(),
				)
			}

			if uc.calls != tt.wantCalls {
				t.Fatalf(
					"usecase calls = %d, want %d",
					uc.calls,
					tt.wantCalls,
				)
			}

			if tt.wantStatus == http.StatusBadRequest {
				var problem struct {
					Code string `json:"code"`
				}

				if err := json.Unmarshal(
					response.Body.Bytes(), &problem,
				); err != nil {
					t.Fatalf("decode problem response: %v", err)
				}

				if problem.Code != "invalid_request" {
					t.Fatalf(
						"problem code = %q, want invalid_request",
						problem.Code,
					)
				}
			}
		})
	}
}
