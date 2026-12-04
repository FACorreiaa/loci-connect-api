package handler

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	chatv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/chat"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/service"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripaction"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

// These tests run the real tripaction.Service behind the real StreamChat with
// every trip-edit flag off (the zero TripEditConfig, as production boots).
// The seams the new engine uses (Route, EditStops, FindPOIsInCity) are
// recorders: flags off, nothing may reach them.

type flagsOffTrips struct{ t *trip.Trip }

func (f flagsOffTrips) GetTrip(_ context.Context, id, userID uuid.UUID) (*trip.Trip, error) {
	if f.t.ID != id || f.t.UserID != userID {
		return nil, trip.ErrNotFound
	}
	cp := *f.t
	return &cp, nil
}

type flagsOffStore struct {
	mu      sync.Mutex
	created int
}

func (s *flagsOffStore) Create(_ context.Context, p *tripaction.Proposal) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.created++
	p.ID, p.Status = uuid.New(), tripaction.StatusPending
	return nil
}

func (*flagsOffStore) Get(context.Context, uuid.UUID, uuid.UUID) (*tripaction.Proposal, error) {
	return nil, tripaction.ErrNotFound
}

func (*flagsOffStore) Transition(context.Context, uuid.UUID, tripaction.Status, tripaction.Status) error {
	return nil
}

func (*flagsOffStore) DismissPending(context.Context, uuid.UUID, tripaction.Kind) error { return nil }

// flagsOffPlans fails the test if the batched stop write is reached.
type flagsOffPlans struct {
	tripaction.Plans
	mu        sync.Mutex
	editStops int
}

func (p *flagsOffPlans) EditStops(context.Context, uuid.UUID, uuid.UUID, int64, trip.EditMeta, []trip.StopOp) (*trip.Trip, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.editStops++
	return nil, nil
}

// flagsOffFinder records edit mode's stored-places-only lookup.
type flagsOffFinder struct {
	mu    sync.Mutex
	calls int
}

func (f *flagsOffFinder) FindPOIsInCity(context.Context, string, string) ([]locitypes.POIDetailedInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return nil, nil
}

// flagsOffSpots is the search card turns have always used for an add_stop.
type flagsOffSpots struct{}

func (flagsOffSpots) SearchPOIsByQueryAndCity(context.Context, string, string) ([]locitypes.POIDetailedInfo, error) {
	return []locitypes.POIDetailedInfo{{ID: uuid.New(), Name: "Pastéis de Belém", Description: "Custard tarts"}}, nil
}

type flagsOffLLM struct{}

func (flagsOffLLM) GenerateText(context.Context, string) (string, error) {
	return `{"actions":[{"kind":"add_stop","day":1,"place":"Pastéis de Belém"}]}`, nil
}

func TestFlagsOffIsTodayPlusPricing(t *testing.T) {
	capabilities := map[string][]chatv1.ClientCapability{
		"client sends the capability": tripEditCapable,
		"client does not":             nil,
	}
	for name, caps := range capabilities {
		t.Run(name, func(t *testing.T) {
			setup := func(t *testing.T) (*meterHarness, *meterRouter, *flagsOffPlans, *flagsOffFinder, *flagsOffStore, *trip.Trip) {
				m := newMeterHarness(t, &meterEditor{}, &countingQuota{}, true)
				tr := &trip.Trip{
					ID: uuid.New(), UserID: m.userID, CityName: "Lisbon", Version: 3,
					Days: []trip.TripDay{{ID: uuid.New(), DayNumber: 1}},
				}
				router, plans, finder, store := &meterRouter{}, &flagsOffPlans{}, &flagsOffFinder{}, &flagsOffStore{}
				real := tripaction.NewService(tripaction.Deps{
					LLM: flagsOffLLM{}, Store: store, Trips: flagsOffTrips{t: tr}, Plans: plans,
					Spots: flagsOffSpots{}, Finder: finder, Meter: tripaction.Unmetered,
					Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
				})
				m.svc.SetTripEditor(real)
				m.svc.SetTripRouter(router)
				m.svc.SetTripEdit(service.TripEditConfig{}) // what production boots with
				return m, router, plans, finder, store, tr
			}
			requireSeamsUntouched := func(t *testing.T, router *meterRouter, plans *flagsOffPlans, finder *flagsOffFinder) {
				t.Helper()
				require.Zero(t, router.count(), "Route is never asked")
				require.Zero(t, plans.editStops, "EditStops is never called")
				require.Zero(t, finder.calls, "FindPOIsInCity is never called")
			}
			noEditEvents := func(t *testing.T, evs []*chatv1.StreamEvent) {
				t.Helper()
				for _, ev := range evs {
					require.NotEqual(t, chatv1.StreamEventType_STREAM_EVENT_TYPE_TRIP_EDIT, ev.GetEventType())
					require.NotEqual(t, chatv1.StreamEventType_STREAM_EVENT_TYPE_TRIP_PICK, ev.GetEventType())
				}
			}

			t.Run("unbound turn runs the pipeline and costs one search", func(t *testing.T) {
				m, router, plans, finder, store, _ := setup(t)
				evs, err := m.stream(t, &chatv1.ChatRequest{
					Message: "add Pastéis de Belém to my latest saved itinerary", CityName: proto.String("Lisbon"), Capabilities: caps,
				})
				require.NoError(t, err)
				require.Equal(t, searchEvents, eventTypes(evs))
				noEditEvents(t, evs)
				require.Equal(t, 1, m.svc.pipelineRuns())
				require.Equal(t, 1, m.quota.count(), "one search unit")
				require.Zero(t, store.created)
				requireSeamsUntouched(t, router, plans, finder)
			})

			t.Run("bound turn is action_proposal cards and costs no search", func(t *testing.T) {
				m, router, plans, finder, store, tr := setup(t)
				evs, err := m.stream(t, &chatv1.ChatRequest{
					Message: "add Pastéis de Belém on day 1", CityName: proto.String("Lisbon"),
					TripId: proto.String(tr.ID.String()), Capabilities: caps,
				})
				require.NoError(t, err)
				require.Equal(t, []chatv1.StreamEventType{
					chatv1.StreamEventType_STREAM_EVENT_TYPE_ACTION_PROPOSAL,
					chatv1.StreamEventType_STREAM_EVENT_TYPE_COMPLETE,
				}, eventTypes(evs))
				noEditEvents(t, evs)
				require.Equal(t, 1, store.created, "one card stored")
				require.Zero(t, m.svc.pipelineRuns())
				require.Zero(t, m.quota.count(), "a card turn costs no search")
				requireSeamsUntouched(t, router, plans, finder)
			})
		})
	}
}
