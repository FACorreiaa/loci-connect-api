package service

import (
	"context"
	"log/slog"
	"strings"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/common"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

// TripFromBookmark rebuilds the trip a legacy bookmark saved, from the
// itinerary its chat session still holds. Nothing is written and no model is
// called.
//
// The session is the bookmark's own, or the one its source interaction
// belongs to. It is returned whenever it is known, even with a nil trip, so
// the caller can still find a trip that session already has.
//
// A nil trip means there is nothing to rebuild from: no session, a session
// that is gone, unreadable or somebody else's, or one holding no stops. Those
// are ordinary for an old bookmark, so they are not errors.
func (l *ServiceImpl) TripFromBookmark(ctx context.Context, userID uuid.UUID, it *locitypes.UserSavedItinerary) (*trip.Trip, *uuid.UUID, error) {
	sessionID := it.SessionID
	if sessionID == nil && it.SourceLlmInteractionID != nil {
		found, err := l.llmInteractionRepo.SessionForInteraction(ctx, userID, *it.SourceLlmInteractionID)
		if err != nil {
			return nil, nil, err
		}
		sessionID = found
	}
	if sessionID == nil {
		return nil, nil, nil
	}

	session, err := l.GetChatSession(ctx, userID, *sessionID)
	if err != nil {
		l.logger.InfoContext(ctx, "bookmark has no readable session",
			slog.String("itinerary_id", it.ID.String()), slog.Any("error", err))
		return nil, sessionID, nil
	}
	data := session.CurrentItinerary
	if data == nil {
		return nil, sessionID, nil
	}

	city := strings.TrimSpace(session.CityName)
	if city == "" {
		city = strings.TrimSpace(data.GeneralCityData.City)
	}
	t := buildTripFromCityResponse(&common.ChatContext{
		UserID:    userID,
		SessionID: *sessionID,
		CityName:  city,
		TripDays:  data.AIItineraryResponse.PlannedDays,
	}, data, "")
	if t == nil {
		return nil, sessionID, nil
	}
	t.CityID = it.PrimaryCityID
	t.ChangeSource = "bookmark"
	// The web client named every save "<City> Itinerary" unless the traveller
	// typed something. Only a name they chose is worth keeping.
	if title := strings.TrimSpace(it.Title); title != "" && !strings.EqualFold(title, city+" Itinerary") {
		t.Title = title
	}
	return t, sessionID, nil
}
