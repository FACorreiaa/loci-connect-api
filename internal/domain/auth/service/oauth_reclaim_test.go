package service_test

import (
	"context"
	"testing"

	"github.com/markbates/goth"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/auth/common"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/auth/service"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/auth/servicetest"
)

func TestLoginOrRegisterOAuth_ExistingPasswordAccount(t *testing.T) {
	ctx := context.Background()
	const password = "Str0ng!Pass"
	login := service.LoginParams{Email: "jane@example.com", Password: password}
	google := &goth.User{UserID: "g-1", Email: "jane@example.com"}

	t.Run("unverified: the password stops working", func(t *testing.T) {
		svc, repo, _, _ := servicetest.NewTestAuthService()
		jane := servicetest.AddUser(repo, t, "jane@example.com", true, servicetest.MustHash(t, password))
		result, isNew, err := svc.LoginOrRegisterOAuth(ctx, "google", google, service.SessionMetadata{})
		require.NoError(t, err)
		require.False(t, isNew)
		require.Equal(t, jane.ID, result.User.ID)
		_, err = svc.Login(ctx, login)
		require.ErrorIs(t, err, common.ErrInvalidCredentials)
	})

	t.Run("verified: the password still works", func(t *testing.T) {
		svc, repo, _, _ := servicetest.NewTestAuthService()
		jane := servicetest.AddUser(repo, t, "jane@example.com", true, servicetest.MustHash(t, password))
		require.NoError(t, repo.VerifyEmail(ctx, jane.ID))
		_, _, err := svc.LoginOrRegisterOAuth(ctx, "google", google, service.SessionMetadata{})
		require.NoError(t, err)
		_, err = svc.Login(ctx, login)
		require.NoError(t, err)
	})

	t.Run("an email Google has not verified changes nothing", func(t *testing.T) {
		svc, repo, _, _ := servicetest.NewTestAuthService()
		servicetest.AddUser(repo, t, "jane@example.com", true, servicetest.MustHash(t, password))
		_, _, err := svc.LoginOrRegisterOAuth(ctx, "google", &goth.User{
			UserID: "g-1", Email: "jane@example.com", RawData: map[string]any{"verified_email": false},
		}, service.SessionMetadata{})
		require.ErrorIs(t, err, service.ErrOAuthEmailUnverified)
		_, err = svc.Login(ctx, login)
		require.NoError(t, err)
	})
}
