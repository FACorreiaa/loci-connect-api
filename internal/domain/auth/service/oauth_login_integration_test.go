//go:build integration

package service_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/markbates/goth"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/auth/common"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/auth/repository"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/auth/service"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/auth/servicetest"
	"github.com/FACorreiaa/loci-connect-api/internal/testsupport"
)

func newOAuthService(t *testing.T) *service.AuthService {
	t.Helper()
	pool, _ := testsupport.StartPostgres(t)
	testsupport.Truncate(t, pool, "user_oauth_identities", "user_sessions", "users")
	// A fresh refresh token per login, as in production: sessions are unique on it.
	tokens := &servicetest.MockTokenManager{GenerateFunc: func(_, _, _, _ string) (*service.TokenPair, error) {
		return &service.TokenPair{AccessToken: "access", RefreshToken: uuid.NewString()}, nil
	}}
	return service.NewAuthService(repository.NewPostgresAuthRepository(pool), tokens,
		&servicetest.MockEmailSender{}, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Hour)
}

// Two people whose provider shares no email must never meet in one account.
func TestLoginOrRegisterOAuth_NoEmail_Integration(t *testing.T) {
	ctx := context.Background()
	svc := newOAuthService(t)

	for _, subject := range []string{"apple-1", "apple-2"} {
		result, _, err := svc.LoginOrRegisterOAuth(ctx, "apple", &goth.User{UserID: subject}, service.SessionMetadata{})
		require.ErrorIs(t, err, service.ErrOAuthEmailMissing, subject)
		require.Nil(t, result, subject)
	}
}

// The part of the email before the @ is not unique across providers; the
// second person to have it still gets an account of their own.
func TestLoginOrRegisterOAuth_TakenUsername_Integration(t *testing.T) {
	ctx := context.Background()
	svc := newOAuthService(t)

	first, isNew, err := svc.LoginOrRegisterOAuth(ctx, "google",
		&goth.User{UserID: "g-1", Email: "john@gmail.com"}, service.SessionMetadata{})
	require.NoError(t, err)
	require.True(t, isNew)
	require.Equal(t, "john", first.User.Username)

	// Usernames are case-insensitive in the database.
	second, isNew, err := svc.LoginOrRegisterOAuth(ctx, "apple",
		&goth.User{UserID: "a-1", Email: "John@icloud.com"}, service.SessionMetadata{})
	require.NoError(t, err)
	require.True(t, isNew)
	require.NotEqual(t, first.User.ID, second.User.ID)
	require.Regexp(t, `^john_[0-9a-f]{8}$`, second.User.Username)
	require.Equal(t, "john", second.User.DisplayName)

	again, isNew, err := svc.LoginOrRegisterOAuth(ctx, "apple",
		&goth.User{UserID: "a-1", Email: "John@icloud.com"}, service.SessionMetadata{})
	require.NoError(t, err)
	require.False(t, isNew)
	require.Equal(t, second.User.ID, again.User.ID)
}

// The repository tells the two collisions apart by constraint name, which only
// the real schema can confirm.
func TestCreateUser_Collisions_Integration(t *testing.T) {
	ctx := context.Background()
	pool, _ := testsupport.StartPostgres(t)
	testsupport.Truncate(t, pool, "users")
	repo := repository.NewPostgresAuthRepository(pool)

	_, err := repo.CreateUser(ctx, "john@gmail.com", "john", "", "John")
	require.NoError(t, err)
	_, err = repo.CreateUser(ctx, "john@icloud.com", "John", "", "John")
	require.ErrorIs(t, err, common.ErrUsernameTaken)
	_, err = repo.CreateUser(ctx, "John@gmail.com", "johnny", "", "John")
	require.ErrorIs(t, err, common.ErrUserAlreadyExists)
}
