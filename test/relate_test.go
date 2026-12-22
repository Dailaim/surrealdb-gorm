package surrealdb_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	surrealdb "github.com/dailaim/surrealdb-gorm/v2"
	"github.com/dailaim/surrealdb-gorm/v2/types"
)

func setupRelateTables(t *testing.T, db *gorm.DB) (*types.RecordID, *types.RecordID) {
	t.Helper()
	const drop = "REMOVE TABLE IF EXISTS rl_person; REMOVE TABLE IF EXISTS rl_knows;"
	db.Exec(drop)
	t.Cleanup(func() { db.Exec(drop) })
	require.NoError(t, db.Exec("DEFINE TABLE rl_person SCHEMALESS; DEFINE TABLE rl_knows SCHEMALESS; CREATE rl_person:a; CREATE rl_person:b;").Error)
	a, err := types.ParseRecordID("rl_person:a")
	require.NoError(t, err)
	b, err := types.ParseRecordID("rl_person:b")
	require.NoError(t, err)
	return a, b
}

func countEdges(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Raw("SELECT count() FROM rl_knows GROUP ALL").Scan(&n).Error)
	return n
}

func TestRelateReturnsEdge(t *testing.T) {
	db := setupDB(t)
	a, b := setupRelateTables(t, db)

	edge, err := surrealdb.Relate(db.WithContext(context.Background()), a, "rl_knows", b, map[string]any{"since": time.Now(), "level": 3})
	require.NoError(t, err)
	require.NotNil(t, edge["id"])
	require.EqualValues(t, 3, edge["level"])

	// nil data is allowed.
	_, err = surrealdb.Relate(db, b, "rl_knows", a, nil)
	require.NoError(t, err)
	require.EqualValues(t, 2, countEdges(t, db))
}

func TestRelateInsideTransaction(t *testing.T) {
	db := setupDB(t)
	a, b := setupRelateTables(t, db)

	// Rolled back: the edge must not survive.
	errRollback := errors.New("rollback")
	err := db.Transaction(func(tx *gorm.DB) error {
		edge, err := surrealdb.Relate(tx, a, "rl_knows", b, nil)
		require.NoError(t, err)
		require.NotNil(t, edge["id"])
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)
	require.EqualValues(t, 0, countEdges(t, db))

	// Committed: the edge is visible afterwards.
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		_, err := surrealdb.Relate(tx, a, "rl_knows", b, map[string]any{"at": time.Now()})
		return err
	}))
	require.EqualValues(t, 1, countEdges(t, db))
}
