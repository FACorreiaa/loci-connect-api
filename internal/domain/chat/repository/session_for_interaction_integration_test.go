//go:build integration

package repository

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSessionForInteraction(t *testing.T) {
	ctx := context.Background()
	repo := NewRepositoryImpl(testChatDB, slog.New(slog.NewTextHandler(io.Discard, nil)))
	owner := newTestUser(t, "session-for-"+uuid.NewString()+"@loci.test")
	stranger := newTestUser(t, "session-for-"+uuid.NewString()+"@loci.test")
	session := uuid.New()
	interaction := func(session *uuid.UUID) uuid.UUID {
		var id uuid.UUID
		require.NoError(t, testChatDB.QueryRow(ctx, `
			INSERT INTO llm_interactions (user_id, session_id, city_name, prompt, response)
			VALUES ($1, $2, 'Porto', 'p', 'r') RETURNING id`, owner, session).Scan(&id))
		return id
	}
	linked, loose := interaction(&session), interaction(nil)

	got, err := repo.SessionForInteraction(ctx, owner, linked)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, session, *got)

	for name, c := range map[string]struct{ user, id uuid.UUID }{
		"no session":      {owner, loose},
		"somebody else's": {stranger, linked},
		"missing":         {owner, uuid.New()},
	} {
		got, err := repo.SessionForInteraction(ctx, c.user, c.id)
		require.NoError(t, err, name)
		assert.Nil(t, got, name)
	}
}
