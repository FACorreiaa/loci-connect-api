//go:build integration

package user

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Everyone who has used the assistant has a chat session. Deleting their
// account failed on it: the sessions' foreign key had no delete rule.
func TestDeleteAccountWithAChat_Integration(t *testing.T) {
	ctx := context.Background()
	id := createTestUserDirectly(t, "leaver", "leaver@example.com", "Lea", "Ver")
	_, err := testUserDB.Exec(ctx, `
		INSERT INTO chat_sessions (id, user_id, created_at, updated_at, expires_at, status, search_type)
		VALUES (gen_random_uuid(), $1, NOW(), NOW(), NOW() + INTERVAL '1 day', 'active', 'itinerary')`, id)
	require.NoError(t, err)

	require.NoError(t, testUserService.DeleteAccount(ctx, id))

	var left int
	require.NoError(t, testUserDB.QueryRow(ctx,
		`SELECT (SELECT COUNT(*) FROM users WHERE id = $1) + (SELECT COUNT(*) FROM chat_sessions WHERE user_id = $1)`,
		id).Scan(&left))
	assert.Zero(t, left)
}

// Walks every foreign key a deleted user reaches and names the ones that would
// refuse the delete. A new table that points at users without a delete rule
// fails here instead of on somebody's account.
func TestNothingBlocksAccountDeletion_Integration(t *testing.T) {
	rows, err := testUserDB.Query(context.Background(), `
		WITH RECURSIVE reached AS (
			SELECT 'users'::regclass::oid AS rel
			UNION
			SELECT c.conrelid
			FROM pg_constraint c JOIN reached r ON c.confrelid = r.rel
			WHERE c.contype = 'f' AND c.confdeltype = 'c'
		)
		SELECT DISTINCT format('%s.%s -> %s (%s)', c.conrelid::regclass, a.attname, c.confrelid::regclass,
			CASE c.confdeltype WHEN 'n' THEN 'SET NULL on a NOT NULL column' ELSE 'no delete rule' END)
		FROM pg_constraint c
		JOIN reached r ON c.confrelid = r.rel
		JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = ANY (c.conkey)
		WHERE c.contype = 'f' AND (c.confdeltype IN ('a', 'r') OR (c.confdeltype = 'n' AND a.attnotnull))
		ORDER BY 1`)
	require.NoError(t, err)
	defer rows.Close()

	var blockers []string
	for rows.Next() {
		var blocker string
		require.NoError(t, rows.Scan(&blocker))
		blockers = append(blockers, blocker)
	}
	require.NoError(t, rows.Err())
	assert.Empty(t, blockers)
}
