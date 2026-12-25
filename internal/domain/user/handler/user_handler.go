package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"connectrpc.com/connect"

	"github.com/FACorreiaa/go-utils/pkg/util"
	commonpb "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/common"
	userpb "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/user"
	"github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/user/userconnect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/push"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/user"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/userdata"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
	"github.com/FACorreiaa/loci-connect-api/pkg/config"
	"github.com/FACorreiaa/loci-connect-api/pkg/interceptors"
)

// UserHandler implements the UserService Connect handlers.
type UserHandler struct {
	userconnect.UnimplementedUserServiceHandler
	service user.UserService
	// exporter assembles the full self-service data export. Optional: without
	// it the export falls back to the profile-only payload it used to return.
	exporter *userdata.Exporter
	// devices is nil until WithPush is called, which is how the handler knows
	// push was never configured rather than merely misconfigured.
	devices push.DeviceStore
	pushCfg config.PushConfig
}

// NewUserHandler constructs a new handler.
func NewUserHandler(svc user.UserService) *UserHandler {
	return &UserHandler{
		service: svc,
	}
}

// SetExporter enables the complete data export. Without it the handler returns
// the profile alone, which is what it did before the exporter existed.
func (h *UserHandler) SetExporter(e *userdata.Exporter) {
	if h != nil {
		h.exporter = e
	}
}

// WithPush enables device registration and hands the handler the VAPID
// config GetPushConfig serves at runtime. Without it, RegisterPushDevice and
// UnregisterPushDevice report the service unavailable and GetPushConfig
// always returns an empty key.
func (h *UserHandler) WithPush(devices push.DeviceStore, cfg config.PushConfig) *UserHandler {
	h.devices = devices
	h.pushCfg = cfg
	return h
}

// GetUserProfile retrieves the user's profile.
func (h *UserHandler) GetUserProfile(
	ctx context.Context,
	req *connect.Request[userpb.GetUserProfileRequest],
) (*connect.Response[userpb.GetUserProfileResponse], error) {
	// The subject is whoever the token says it is, never whoever the request
	// body says it is. This used to read req.Msg.GetUserId() first and fall
	// back to the token, which let any authenticated caller read any other
	// user's profile by putting their id in the body. The proto field stays —
	// clients still send it — but it is not trusted for anything.
	userIDStr, ok := interceptors.GetUserIDFromContext(ctx)
	if !ok || userIDStr == "" {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("authentication required"))
	}

	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid user id: %w", err))
	}

	profile, err := h.service.GetUserProfile(ctx, userID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	return connect.NewResponse(&userpb.GetUserProfileResponse{
		Profile: toProtoProfile(profile),
	}), nil
}

// UpdateUserProfile updates the user's profile.
func (h *UserHandler) UpdateUserProfile(
	ctx context.Context,
	req *connect.Request[userpb.UpdateUserProfileRequest],
) (*connect.Response[commonpb.Response], error) {
	userIDStr, ok := interceptors.GetUserIDFromContext(ctx)
	if !ok || userIDStr == "" {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("authentication required"))
	}

	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid user id: %w", err))
	}

	params := fromUpdateProto(req.Msg.GetParams())
	// The proto pattern checks the shape of a zone name; tzdata is the only
	// authority on whether one exists. Rejecting here is the difference between
	// "Atlantic/Madiera" failing now, with the field named, and a scheduled
	// notification failing silently at 9pm in a zone that does not resolve.
	if err := validateTimezone(params.Timezone); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	if err := h.service.UpdateUserProfile(ctx, userID, params); err != nil {
		if errors.Is(err, user.ErrEmailNeedsConfirmation) {
			return nil, connect.NewError(connect.CodeFailedPrecondition, err)
		}
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	msg := "profile updated"
	return connect.NewResponse(&commonpb.Response{Success: true, Message: &msg}), nil
}

// toProtoProfile converts a domain UserProfile to proto UserProfile.
func toProtoProfile(p *locitypes.UserProfile) *userpb.UserProfile {
	if p == nil {
		return nil
	}

	proto := &userpb.UserProfile{
		Id:        p.ID.String(),
		Email:     p.Email,
		IsActive:  p.IsActive,
		CreatedAt: timestamppb.New(p.CreatedAt),
		UpdatedAt: timestamppb.New(p.UpdatedAt),
	}

	if p.Username != nil {
		proto.Username = p.Username
	}
	if p.Firstname != nil {
		proto.Firstname = p.Firstname
	}
	if p.Lastname != nil {
		proto.Lastname = p.Lastname
	}
	if p.PhoneNumber != nil {
		proto.PhoneNumber = p.PhoneNumber
	}
	if p.Age != nil {
		proto.Age = util.Ptr(int32(*p.Age))
	}
	if p.City != nil {
		proto.City = p.City
	}
	if p.Country != nil {
		proto.Country = p.Country
	}
	if p.AboutYou != nil {
		proto.AboutYou = p.AboutYou
	}
	if p.Bio != nil {
		proto.Bio = p.Bio
	}
	if p.Location != nil {
		proto.Location = p.Location
	}
	if p.DisplayName != nil {
		proto.DisplayName = p.DisplayName
	}
	if p.ProfileImageURL != nil {
		proto.ProfileImageUrl = p.ProfileImageURL
	}
	if p.Theme != nil {
		proto.Theme = p.Theme
	}
	if p.Language != nil {
		proto.Language = p.Language
	}
	if p.Timezone != nil {
		proto.Timezone = p.Timezone
	}
	if p.Units != nil {
		proto.Units = p.Units
	}
	if p.Currency != nil {
		proto.Currency = p.Currency
	}
	if p.EmailVerifiedAt != nil {
		proto.EmailVerifiedAt = timestamppb.New(*p.EmailVerifiedAt)
	}
	if p.LastLoginAt != nil {
		proto.LastLoginAt = timestamppb.New(*p.LastLoginAt)
	}

	proto.JoinedDate = timestamppb.New(p.JoinedDate)
	proto.Interests = p.Interests
	proto.Badges = p.Badges

	// The repository fills Avatar and Stats on every profile it loads and this
	// mapper dropped both, so the fields were null on the wire for every user.
	// The avatar in particular meant the client had to fall back to
	// profile_image_url and could never tell the two apart.
	if p.Avatar != nil {
		proto.Avatar = p.Avatar
	}
	if p.Stats != nil {
		proto.Stats = &userpb.UserStats{
			PlacesVisited:  int32(p.Stats.PlacesVisited),
			ReviewsWritten: int32(p.Stats.ReviewsWritten),
			ListsCreated:   int32(p.Stats.ListsCreated),
			Followers:      int32(p.Stats.Followers),
			Following:      int32(p.Stats.Following),
		}
	}

	return proto
}

// fromUpdateProto converts proto UpdateProfileParams to domain UpdateProfileParams.
func fromUpdateProto(p *userpb.UpdateProfileParams) locitypes.UpdateProfileParams {
	if p == nil {
		return locitypes.UpdateProfileParams{}
	}

	params := locitypes.UpdateProfileParams{}

	if p.Username != nil {
		params.Username = p.Username
	}
	if p.PhoneNumber != nil {
		params.PhoneNumber = p.PhoneNumber
	}
	if p.Email != nil {
		params.Email = p.Email
	}
	if p.DisplayName != nil {
		params.DisplayName = p.DisplayName
	}
	if p.ProfileImageUrl != nil {
		params.ProfileImageURL = p.ProfileImageUrl
	}
	if p.Firstname != nil {
		params.Firstname = p.Firstname
	}
	if p.Lastname != nil {
		params.Lastname = p.Lastname
	}
	if p.Age != nil {
		age := int(*p.Age)
		params.Age = &age
	}
	if p.City != nil {
		params.City = p.City
	}
	if p.Country != nil {
		params.Country = p.Country
	}
	if p.AboutYou != nil {
		params.AboutYou = p.AboutYou
	}
	if p.Location != nil {
		params.Location = p.Location
	}
	if len(p.Interests) > 0 {
		params.Interests = &p.Interests
	}
	if len(p.Badges) > 0 {
		params.Badges = &p.Badges
	}
	if p.Theme != nil {
		params.Theme = p.Theme
	}
	if p.Language != nil {
		params.Language = p.Language
	}
	if p.Timezone != nil {
		params.Timezone = p.Timezone
	}
	if p.Units != nil {
		params.Units = p.Units
	}
	if p.Currency != nil {
		params.Currency = p.Currency
	}

	return params
}

// validateTimezone reports whether a zone name resolves against the tzdata the
// server runs with.
//
// Nil is fine — a partial update that does not mention the timezone leaves it
// alone. An empty string is also fine, and means "clear it": that is how
// somebody goes back to letting the browser guess.
func validateTimezone(tz *string) error {
	if tz == nil || *tz == "" {
		return nil
	}
	if _, err := time.LoadLocation(*tz); err != nil {
		return fmt.Errorf("%q is not a time zone this server knows: %w", *tz, err)
	}
	return nil
}

// ExportUserData returns a machine-readable copy of the caller's data (GDPR-style
// self-service). Currently the user profile; extend as more owned data is surfaced.
func (h *UserHandler) ExportUserData(
	ctx context.Context,
	_ *connect.Request[userpb.ExportUserDataRequest],
) (*connect.Response[userpb.ExportUserDataResponse], error) {
	userIDStr, ok := interceptors.GetUserIDFromContext(ctx)
	if !ok || userIDStr == "" {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("authentication required"))
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid user id: %w", err))
	}

	profile, err := h.service.GetUserProfile(ctx, userID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	var data []byte
	if h.exporter != nil {
		bundle, buildErr := h.exporter.Build(ctx, userID, profile)
		if buildErr != nil {
			return nil, connect.NewError(connect.CodeInternal, buildErr)
		}
		data, err = bundle.JSON()
	} else {
		// Fallback for a handler constructed without an exporter.
		payload := map[string]any{
			"exported_at": time.Now().UTC().Format(time.RFC3339),
			"profile":     profile,
		}
		data, err = json.MarshalIndent(payload, "", "  ")
	}
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("marshal export: %w", err))
	}

	return connect.NewResponse(&userpb.ExportUserDataResponse{
		Data:        data,
		ContentType: "application/json",
		Filename:    "loci-data-export.json",
	}), nil
}

// DeleteAccount permanently deletes the caller's account. Gated on an explicit
// "DELETE" confirmation to guard against accidental calls. Irreversible.
func (h *UserHandler) DeleteAccount(
	ctx context.Context,
	req *connect.Request[userpb.DeleteAccountRequest],
) (*connect.Response[commonpb.Response], error) {
	userIDStr, ok := interceptors.GetUserIDFromContext(ctx)
	if !ok || userIDStr == "" {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("authentication required"))
	}
	if req.Msg.GetConfirmation() != "DELETE" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New(`confirmation must be "DELETE"`))
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid user id: %w", err))
	}

	if err := h.service.DeleteAccount(ctx, userID); err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	msg := "account permanently deleted"
	return connect.NewResponse(&commonpb.Response{Success: true, Message: &msg}), nil
}

// GetNotificationSettings returns the caller's notification switches.
//
// These lived in browser localStorage keyed by user id, so they did not follow
// the account between devices and nothing server-side could read them.
// search_finished is delivered as a push to the account's registered devices;
// the others still just record a preference.
func (h *UserHandler) GetNotificationSettings(
	ctx context.Context,
	_ *connect.Request[userpb.GetNotificationSettingsRequest],
) (*connect.Response[userpb.NotificationSettings], error) {
	userID, err := callerUserID(ctx)
	if err != nil {
		return nil, err
	}

	settings, err := h.service.GetNotificationSettings(ctx, userID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(toProtoNotificationSettings(settings)), nil
}

// UpdateNotificationSettings applies a partial update and returns the result.
func (h *UserHandler) UpdateNotificationSettings(
	ctx context.Context,
	req *connect.Request[userpb.UpdateNotificationSettingsRequest],
) (*connect.Response[userpb.NotificationSettings], error) {
	userID, err := callerUserID(ctx)
	if err != nil {
		return nil, err
	}

	// Absent means the request did not mention that switch, which is different
	// from switching it off.
	settings, err := h.service.UpdateNotificationSettings(ctx, userID, locitypes.UpdateNotificationSettingsParams{
		Recommendations: req.Msg.Recommendations,
		TripReminders:   req.Msg.TripReminders,
		SearchFinished:  req.Msg.SearchFinished,
		FriendActivity:  req.Msg.FriendActivity,

		LeaderboardVisible: req.Msg.LeaderboardVisible,
		StreakReminders:    req.Msg.StreakReminders,
		ProgressUpdates:    req.Msg.ProgressUpdates,
		CityBoardVisible:   req.Msg.CityBoardVisible,
		NearbyFits:         req.Msg.NearbyFits,
		Cheers:             req.Msg.Cheers,
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(toProtoNotificationSettings(settings)), nil
}

func toProtoNotificationSettings(s *locitypes.NotificationSettings) *userpb.NotificationSettings {
	if s == nil {
		return &userpb.NotificationSettings{}
	}
	return &userpb.NotificationSettings{
		Recommendations: s.Recommendations,
		TripReminders:   s.TripReminders,
		SearchFinished:  s.SearchFinished,
		FriendActivity:  s.FriendActivity,
		UpdatedAt:       timestamppb.New(s.UpdatedAt),

		LeaderboardVisible: s.LeaderboardVisible,
		StreakReminders:    s.StreakReminders,
		ProgressUpdates:    s.ProgressUpdates,
		CityBoardVisible:   s.CityBoardVisible,
		NearbyFits:         s.NearbyFits,
		Cheers:             s.Cheers,
	}
}

var platformNames = map[userpb.PushPlatform]string{
	userpb.PushPlatform_PUSH_PLATFORM_WEB_PUSH: "web_push",
	userpb.PushPlatform_PUSH_PLATFORM_APNS:     "apns",
}

// maxUserAgentLen bounds what a client-supplied User-Agent header can cost us
// to store; nothing legitimate needs more than this.
const maxUserAgentLen = 512

// endpointPrefix is enough of a token or subscription URL to match a log line
// to a device without writing the whole credential into the logs.
func endpointPrefix(endpoint string) string {
	const n = 8
	if len(endpoint) <= n {
		return endpoint
	}
	return endpoint[:n] + "…"
}

// truncateUTF8 caps s at maxBytes and always returns valid UTF-8, dropping
// any invalid bytes. Slicing a string by byte count alone can split a
// multi-byte rune in half, and a header can arrive with invalid bytes in the
// first place; Postgres's UTF8 encoding rejects either outright, which is how
// a User-Agent header that happened to end mid-emoji turned "truncate for
// safety" into a 500 on RegisterPushDevice.
func truncateUTF8(s string, maxBytes int) string {
	return strings.ToValidUTF8(s[:min(len(s), maxBytes)], "")
}

// RegisterPushDevice records where the caller's finished searches should be
// announced. Re-registering refreshes it.
func (h *UserHandler) RegisterPushDevice(ctx context.Context, req *connect.Request[userpb.RegisterPushDeviceRequest]) (*connect.Response[commonpb.Response], error) {
	userID, err := callerUserID(ctx)
	if err != nil {
		return nil, err
	}
	if h.devices == nil {
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("push is not configured"))
	}
	platform, ok := platformNames[req.Msg.GetPlatform()]
	if !ok {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("unknown platform"))
	}
	device := push.Device{
		UserID:   userID,
		Platform: platform,
		Endpoint: req.Msg.GetEndpoint(),
		P256dh:   req.Msg.GetP256Dh(),
		Auth:     req.Msg.GetAuth(),
	}
	switch platform {
	case push.PlatformWebPush:
		// The endpoint is client-supplied. Without this allow-list a signed-in
		// user could register an internal cluster address here and have the
		// sender POST to it on their behalf — an SSRF from inside the auth
		// boundary rather than outside it.
		if !push.ValidWebPushEndpoint(req.Msg.GetEndpoint()) {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("unsupported push endpoint"))
		}
		if req.Msg.GetP256Dh() == "" || req.Msg.GetAuth() == "" {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("web push needs p256dh and auth"))
		}
	case push.PlatformAPNS:
		// The token, topic and environment are what the sender puts in the
		// request to Apple, so each is checked against what we own: a real
		// device token, one of our bundle ids, one of Apple's two hosts.
		if !push.ValidAPNSToken(req.Msg.GetEndpoint()) {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("apns needs a 64-character hex device token"))
		}
		if !h.pushCfg.APNSTopicAllowed(req.Msg.GetApnsTopic()) {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("unknown apns topic"))
		}
		if !push.ValidAPNSEnvironment(req.Msg.GetApnsEnvironment()) {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("apns environment must be production or sandbox"))
		}
		device.APNSTopic = req.Msg.GetApnsTopic()
		device.APNSEnvironment = req.Msg.GetApnsEnvironment()
		if device.APNSEnvironment == "" {
			device.APNSEnvironment = push.APNSEnvironmentProduction
		}
	}
	userAgent := truncateUTF8(req.Header().Get("User-Agent"), maxUserAgentLen)
	if err := h.devices.Upsert(ctx, device, userAgent); err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	slog.Default().Info("push device registered", "user_id", userID, "platform", device.Platform,
		"apns_topic", device.APNSTopic, "apns_environment", device.APNSEnvironment, "endpoint_prefix", endpointPrefix(device.Endpoint))
	return connect.NewResponse(&commonpb.Response{Success: true}), nil
}

// UnregisterPushDevice stops announcing finished searches to one endpoint.
func (h *UserHandler) UnregisterPushDevice(ctx context.Context, req *connect.Request[userpb.UnregisterPushDeviceRequest]) (*connect.Response[commonpb.Response], error) {
	userID, err := callerUserID(ctx)
	if err != nil {
		return nil, err
	}
	if h.devices != nil {
		if err := h.devices.Remove(ctx, userID, req.Msg.GetEndpoint()); err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
	}
	return connect.NewResponse(&commonpb.Response{Success: true}), nil
}

// GetPushConfig hands out the VAPID public key at runtime rather than as a
// build variable: the Workers Builds deploy has no env and races the
// Actions one, so a baked-in key would vanish whenever it won.
func (h *UserHandler) GetPushConfig(ctx context.Context, _ *connect.Request[userpb.GetPushConfigRequest]) (*connect.Response[userpb.PushConfig], error) {
	if _, err := callerUserID(ctx); err != nil {
		return nil, err
	}
	key := ""
	if h.pushCfg.WebPushEnabled() {
		key = h.pushCfg.VAPIDPublicKey
	}
	return connect.NewResponse(&userpb.PushConfig{VapidPublicKey: key}), nil
}

// callerUserID resolves the authenticated subject from the token claims. The
// request body is never consulted for identity on this service.
func callerUserID(ctx context.Context) (uuid.UUID, error) {
	userIDStr, ok := interceptors.GetUserIDFromContext(ctx)
	if !ok || userIDStr == "" {
		return uuid.Nil, connect.NewError(connect.CodeUnauthenticated, errors.New("authentication required"))
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		return uuid.Nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid user id: %w", err))
	}
	return userID, nil
}
