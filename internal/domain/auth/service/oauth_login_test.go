package service_test

import (
	"context"
	"testing"

	"github.com/markbates/goth"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/auth/service"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/auth/servicetest"
)

func TestLoginOrRegisterOAuth_NoEmail(t *testing.T) {
	ctx := context.Background()
	svc, repo, _, _ := servicetest.NewTestAuthService()

	_, _, err := svc.LoginOrRegisterOAuth(ctx, "apple", &goth.User{UserID: "new", Email: " "}, service.SessionMetadata{})
	require.ErrorIs(t, err, service.ErrOAuthEmailMissing)
	require.Empty(t, repo.Users)
	require.Empty(t, repo.Identities)

	// Somebody already linked is found by subject, so the email is not needed.
	jane := servicetest.AddUser(repo, t, "jane@example.com", true, "")
	repo.Identities["apple:known"] = jane.ID
	result, isNew, err := svc.LoginOrRegisterOAuth(ctx, "apple", &goth.User{UserID: "known"}, service.SessionMetadata{})
	require.NoError(t, err)
	require.False(t, isNew)
	require.Equal(t, jane.ID, result.User.ID)
}

func TestLoginOrRegisterOAuth_TakenUsername(t *testing.T) {
	ctx := context.Background()
	svc, _, _, _ := servicetest.NewTestAuthService()

	first, _, err := svc.LoginOrRegisterOAuth(ctx, "google",
		&goth.User{UserID: "g-1", Email: "john@gmail.com"}, service.SessionMetadata{})
	require.NoError(t, err)
	require.Equal(t, "john", first.User.Username)

	second, isNew, err := svc.LoginOrRegisterOAuth(ctx, "apple",
		&goth.User{UserID: "a-1", Email: "john@icloud.com"}, service.SessionMetadata{})
	require.NoError(t, err)
	require.True(t, isNew)
	require.NotEqual(t, first.User.ID, second.User.ID)
	require.Regexp(t, `^john_[0-9a-f]{8}$`, second.User.Username)
	require.Equal(t, "john", second.User.DisplayName)
}
