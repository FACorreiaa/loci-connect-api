package handler

import (
	"context"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	userpb "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/user"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/user"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
	"github.com/FACorreiaa/loci-connect-api/pkg/interceptors"
)

// recordingUserService captures the id the handler asked for, which is the
// only thing these tests care about.
type recordingUserService struct {
	askedFor           uuid.UUID
	notificationParams locitypes.UpdateNotificationSettingsParams
}

func (r *recordingUserService) GetUserProfile(_ context.Context, userID uuid.UUID) (*locitypes.UserProfile, error) {
	r.askedFor = userID
	return &locitypes.UserProfile{ID: userID}, nil
}

func (r *recordingUserService) UpdateUserProfile(context.Context, uuid.UUID, locitypes.UpdateProfileParams) error {
	return nil
}
func (r *recordingUserService) UpdateLastLogin(context.Context, uuid.UUID) error     { return nil }
func (r *recordingUserService) MarkEmailAsVerified(context.Context, uuid.UUID) error { return nil }
func (r *recordingUserService) DeactivateUser(context.Context, uuid.UUID) error      { return nil }
func (r *recordingUserService) ReactivateUser(context.Context, uuid.UUID) error      { return nil }
func (r *recordingUserService) DeleteAccount(context.Context, uuid.UUID) error       { return nil }

// GetUserProfile used to read user_id out of the request body and fall back to
// the token only when it was empty. Anyone with an account could then read
// anyone else's profile by naming them in the body. The token is now the only
// thing that decides whose profile comes back.
func TestGetUserProfileIgnoresUserIDInRequestBody(t *testing.T) {
	caller := uuid.New()
	victim := uuid.New()

	svc := &recordingUserService{}
	h := NewUserHandler(svc)

	ctx := context.WithValue(context.Background(), interceptors.UserIDKey, caller.String())
	victimID := victim.String()
	resp, err := h.GetUserProfile(ctx, connect.NewRequest(&userpb.GetUserProfileRequest{
		UserId: &victimID,
	}))
	if err != nil {
		t.Fatalf("GetUserProfile returned %v, want nil", err)
	}

	if svc.askedFor != caller {
		t.Errorf("service was asked for %s, want the caller %s", svc.askedFor, caller)
	}
	if svc.askedFor == victim {
		t.Fatal("handler fetched the profile named in the request body — the IDOR is back")
	}
	if got := resp.Msg.GetProfile().GetId(); got != caller.String() {
		t.Errorf("returned profile id = %s, want the caller %s", got, caller)
	}
}

// Without a token there is nobody to act as, whatever the body claims.
func TestGetUserProfileWithoutTokenIsUnauthenticated(t *testing.T) {
	someone := uuid.New().String()
	h := NewUserHandler(&recordingUserService{})

	_, err := h.GetUserProfile(context.Background(), connect.NewRequest(&userpb.GetUserProfileRequest{
		UserId: &someone,
	}))
	if err == nil {
		t.Fatal("GetUserProfile with no token = nil error, want unauthenticated")
	}
	if code := connect.CodeOf(err); code != connect.CodeUnauthenticated {
		t.Errorf("code = %v, want %v", code, connect.CodeUnauthenticated)
	}
}

// toProtoProfile populated neither Avatar nor Stats, although the repository
// sets both on every profile it loads, so both were null on the wire for every
// user. The profile screen worked around the missing avatar by reading
// profile_image_url and filled the missing stats with hardcoded zeros.
func TestToProtoProfileCarriesAvatarAndStats(t *testing.T) {
	avatar := "https://example.test/a.png"
	p := &locitypes.UserProfile{
		ID:     uuid.New(),
		Email:  "someone@example.test",
		Avatar: &avatar,
		Stats: &locitypes.UserStats{
			PlacesVisited: 7,
			ListsCreated:  3,
		},
	}

	out := toProtoProfile(p)

	if out.GetAvatar() != avatar {
		t.Errorf("avatar = %q, want %q", out.GetAvatar(), avatar)
	}
	if out.GetStats() == nil {
		t.Fatal("stats were dropped")
	}
	if got := out.GetStats().GetPlacesVisited(); got != 7 {
		t.Errorf("places visited = %d, want 7", got)
	}
	if got := out.GetStats().GetListsCreated(); got != 3 {
		t.Errorf("lists created = %d, want 3", got)
	}
}

func (r *recordingUserService) GetNotificationSettings(context.Context, uuid.UUID) (*locitypes.NotificationSettings, error) {
	return &locitypes.NotificationSettings{}, nil
}

func (r *recordingUserService) UpdateNotificationSettings(_ context.Context, _ uuid.UUID, params locitypes.UpdateNotificationSettingsParams) (*locitypes.NotificationSettings, error) {
	r.notificationParams = params
	return &locitypes.NotificationSettings{}, nil
}

// A request that mentions one switch must not silently switch the other off.
// The client sends whichever toggle the person actually moved.
func TestUpdateNotificationSettingsIsAPartialUpdate(t *testing.T) {
	caller := uuid.New()
	svc := &recordingUserService{}
	h := NewUserHandler(svc)

	ctx := context.WithValue(context.Background(), interceptors.UserIDKey, caller.String())
	on := true
	if _, err := h.UpdateNotificationSettings(ctx, connect.NewRequest(&userpb.UpdateNotificationSettingsRequest{
		Recommendations: &on,
	})); err != nil {
		t.Fatalf("UpdateNotificationSettings: %v", err)
	}

	if svc.notificationParams.Recommendations == nil || !*svc.notificationParams.Recommendations {
		t.Error("recommendations should have been set to true")
	}
	if svc.notificationParams.TripReminders != nil {
		t.Error("trip reminders were not mentioned and must stay nil, not be switched off")
	}
}

// Notification settings are the caller's own, taken from the token.
func TestNotificationSettingsRequireAToken(t *testing.T) {
	h := NewUserHandler(&recordingUserService{})

	_, err := h.GetNotificationSettings(context.Background(), connect.NewRequest(&userpb.GetNotificationSettingsRequest{}))
	if code := connect.CodeOf(err); code != connect.CodeUnauthenticated {
		t.Errorf("code = %v, want %v", code, connect.CodeUnauthenticated)
	}
}

type emailRefusingService struct{ recordingUserService }

func (*emailRefusingService) UpdateUserProfile(context.Context, uuid.UUID, locitypes.UpdateProfileParams) error {
	return user.ErrEmailNeedsConfirmation
}

// The person can fix this one, so it must not read as a server fault.
func TestUpdateUserProfileRefusedEmailIsAFailedPrecondition(t *testing.T) {
	ctx := context.WithValue(context.Background(), interceptors.UserIDKey, uuid.NewString())
	email := "stranger@example.com"
	_, err := NewUserHandler(&emailRefusingService{}).UpdateUserProfile(ctx, connect.NewRequest(
		&userpb.UpdateUserProfileRequest{Params: &userpb.UpdateProfileParams{Email: &email}}))
	if got := connect.CodeOf(err); got != connect.CodeFailedPrecondition {
		t.Fatalf("code = %v, want failed_precondition", got)
	}
}
