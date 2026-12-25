//go:build integration

package service_test

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/markbates/goth"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/auth/common"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/auth/repository"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/auth/service"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/auth/servicetest"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/user"
	"github.com/FACorreiaa/loci-connect-api/internal/testsupport"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

const reclaimPassword = "Str0ng!Pass"

func newReclaimService(t *testing.T) (*service.AuthService, *pgxpool.Pool) {
	t.Helper()
	pool, _ := testsupport.StartPostgres(t)
	testsupport.Truncate(t, pool, "users")
	// Sessions are unique on the refresh token, so each login needs its own.
	tokens := &servicetest.MockTokenManager{GenerateFunc: func(_, _, _, _ string) (*service.TokenPair, error) {
		return &service.TokenPair{AccessToken: "access", RefreshToken: uuid.NewString()}, nil
	}}
	return service.NewAuthService(repository.NewPostgresAuthRepository(pool), tokens,
		&servicetest.MockEmailSender{}, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Hour), pool
}

func countRows(t *testing.T, pool *pgxpool.Pool, table string, userID uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(context.Background(),
		"SELECT count(*) FROM "+table+" WHERE user_id = $1", userID).Scan(&n), table)
	return n
}

// Somebody registers an address that is not theirs and leaves themselves every
// way back in. When the owner signs in with Google, none of them still works.
func TestLoginOrRegisterOAuth_ReclaimsUnverifiedAccount_Integration(t *testing.T) {
	ctx := context.Background()
	svc, pool := newReclaimService(t)
	meta := service.SessionMetadata{}

	registered, err := svc.RegisterUser(ctx, service.RegisterParams{
		Email: "owner@example.com", Username: "intruder", Password: reclaimPassword, DisplayName: "Intruder",
	})
	require.NoError(t, err)
	id := registered.User.ID

	secret := strings.Repeat("x", 40)
	seeds := map[string]string{
		"user_oauth_identities":   `INSERT INTO user_oauth_identities (provider_name, provider_user_id, user_id) VALUES ('apple', 'intruder', $1)`,
		"user_mfa":                `INSERT INTO user_mfa (user_id, secret_encrypted) VALUES ($1, '\x01')`,
		"user_mfa_recovery_codes": `INSERT INTO user_mfa_recovery_codes (user_id, code_hash) VALUES ($1, 'h')`,
		"user_providers":          `INSERT INTO user_providers (user_id, provider, provider_user_id) VALUES ($1, 'facebook', 'fb')`,
		"user_facebook_friends":   `INSERT INTO user_facebook_friends (user_id, facebook_id) VALUES ($1, 'friend')`,
		"messaging_links":         `INSERT INTO messaging_links (user_id, platform, external_id) VALUES ($1, 'telegram', '1')`,
		"messaging_link_codes":    `INSERT INTO messaging_link_codes (code_hash, user_id, platform, expires_at) VALUES ('\x02', $1, 'telegram', NOW() + interval '1 hour')`,
		"calendar_connections":    `INSERT INTO calendar_connections (user_id, provider, refresh_token) VALUES ($1, 'google', '` + secret + `')`,
		"calendar_feeds":          `INSERT INTO calendar_feeds (user_id, token) VALUES ($1, '` + secret + `')`,
		"push_devices":            `INSERT INTO push_devices (user_id, platform, endpoint) VALUES ($1, 'apns', 'e')`,
		"integration_connections": `INSERT INTO integration_connections (user_id, provider, endpoint) VALUES ($1, 'dawarich', 'https://example.com')`,
		"user_ai_credentials":     `INSERT INTO user_ai_credentials (user_id, provider, api_key) VALUES ($1, 'openai', '` + secret + `')`,
	}
	for table, insert := range seeds {
		_, err := pool.Exec(ctx, insert, id)
		require.NoError(t, err, table)
	}
	_, err = pool.Exec(ctx, `INSERT INTO api_keys (user_id, name, key_prefix, key_hash) VALUES ($1, 'k', 'p', '\x03')`, id)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE users SET phone = '+351900000000', phone_verified_at = NOW(), pending_email = 'intruder@example.com' WHERE id = $1`, id)
	require.NoError(t, err)

	owner, isNew, err := svc.LoginOrRegisterOAuth(ctx, "google",
		&goth.User{UserID: "g-owner", Email: "owner@example.com"}, meta)
	require.NoError(t, err)
	require.False(t, isNew)
	require.Equal(t, id, owner.User.ID)

	_, err = svc.Login(ctx, service.LoginParams{Email: "owner@example.com", Password: reclaimPassword})
	require.ErrorIs(t, err, common.ErrInvalidCredentials)
	_, err = svc.Login(ctx, service.LoginParams{Email: "owner@example.com", Password: ""})
	require.ErrorIs(t, err, common.ErrInvalidCredentials)
	for table := range seeds {
		want := 0
		if table == "user_oauth_identities" {
			want = 1 // the owner's own
		}
		require.Equal(t, want, countRows(t, pool, table, id), table)
	}
	require.Equal(t, 1, countRows(t, pool, "user_sessions", id), "only the owner's session")
	require.Zero(t, countRows(t, pool, "user_tokens", id))
	var clean bool
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT phone IS NULL AND phone_verified_at IS NULL AND pending_email IS NULL AND email_verified_at IS NOT NULL
		   AND NOT EXISTS (SELECT 1 FROM api_keys WHERE user_id = users.id AND revoked_at IS NULL)
		FROM users WHERE id = $1`, id).Scan(&clean))
	require.True(t, clean)

	// Now verified, so adding a second provider signs nobody out.
	again, _, err := svc.LoginOrRegisterOAuth(ctx, "apple",
		&goth.User{UserID: "a-owner", Email: "owner@example.com"}, meta)
	require.NoError(t, err)
	require.Equal(t, id, again.User.ID)
	require.Equal(t, 2, countRows(t, pool, "user_sessions", id))
	require.Equal(t, 2, countRows(t, pool, "user_oauth_identities", id))
}

// An account made through Google is verified, until its email is changed to one
// nobody has proved. Otherwise the change would carry the mark to a stranger's
// address.
func TestLoginOrRegisterOAuth_ChangedEmailIsUnverified_Integration(t *testing.T) {
	ctx := context.Background()
	svc, pool := newReclaimService(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	profiles := user.NewUserService(user.NewPostgresUserRepo(pool, logger), logger)
	meta := service.SessionMetadata{}

	intruder, _, err := svc.LoginOrRegisterOAuth(ctx, "google",
		&goth.User{UserID: "g-intruder", Email: "intruder@example.com"}, meta)
	require.NoError(t, err)
	id := intruder.User.ID
	verified := func() (ok bool) {
		require.NoError(t, pool.QueryRow(ctx, `SELECT email_verified_at IS NOT NULL FROM users WHERE id = $1`, id).Scan(&ok))
		return ok
	}
	require.True(t, verified())

	same, victim := "intruder@example.com", "victim@example.com"
	require.NoError(t, profiles.UpdateUserProfile(ctx, id, locitypes.UpdateProfileParams{Email: &same}))
	require.True(t, verified(), "saving the same address changes nothing")
	require.ErrorIs(t, profiles.UpdateUserProfile(ctx, id, locitypes.UpdateProfileParams{Email: &victim}),
		user.ErrEmailNeedsConfirmation)
	require.True(t, verified(), "a refused address changes nothing")

	require.NoError(t, repository.NewPostgresAuthRepository(pool).UpdateEmail(ctx, id, victim))
	require.False(t, verified())

	_, _, err = svc.LoginOrRegisterOAuth(ctx, "google", &goth.User{UserID: "g-victim", Email: victim}, meta)
	require.NoError(t, err)
	require.Equal(t, 1, countRows(t, pool, "user_oauth_identities", id), "the intruder's Google link is gone")
	require.Equal(t, 1, countRows(t, pool, "user_sessions", id))
}
