package city

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/pashagolub/pgxmock/v5"
)

// The place hero hands these queries a device position. A failed query must
// not carry it into an error that a caller then logs.
func TestNearestCityErrorsCarryNoCoordinates(t *testing.T) {
	mock, err := pgxmock.NewPool()
	if err != nil {
		t.Fatalf("pgxmock.NewPool: %v", err)
	}
	defer mock.Close()

	mock.ExpectQuery("FROM cities").
		WithArgs(pgxmock.AnyArg(), pgxmock.AnyArg(), pgxmock.AnyArg()).
		WillReturnError(errors.New("boom"))
	repo := NewCityRepository(mock, slog.Default())

	_, err = repo.NearestCity(context.Background(), 38.71, -9.13, 15)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("want an error wrapping boom, got %v", err)
	}
	for _, leaked := range []string{"38.71", "-9.13"} {
		if strings.Contains(err.Error(), leaked) {
			t.Fatalf("error %q leaks coordinate %s", err, leaked)
		}
	}
}

func TestPlaceCityByIDErrorsCarryNoCoordinates(t *testing.T) {
	mock, err := pgxmock.NewPool()
	if err != nil {
		t.Fatalf("pgxmock.NewPool: %v", err)
	}
	defer mock.Close()

	mock.ExpectQuery("FROM cities").
		WithArgs(pgxmock.AnyArg()).
		WillReturnError(errors.New("boom"))
	repo := NewCityRepository(mock, slog.Default())

	_, err = repo.PlaceCityByID(context.Background(), uuid.New())
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("want an error wrapping boom, got %v", err)
	}
}
