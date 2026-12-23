package surrealdb_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/dailaim/surrealdb-gorm/v2"
	"github.com/dailaim/surrealdb-gorm/v2/models"
)

type LiveUser struct {
	models.BaseModel
	Name string `json:"name"`
}

// nextLive waits for the next notification, failing the test on timeout or
// if the channel was closed.
func nextLive(t *testing.T, live *surrealdb.LiveQuery) surrealdb.LiveNotification {
	t.Helper()
	select {
	case n, ok := <-live.Notifications():
		require.True(t, ok, "notifications channel closed unexpectedly")
		return n
	case <-time.After(10 * time.Second):
		t.Fatal("no live notification within 10s")
	}
	return surrealdb.LiveNotification{}
}

// requireLiveClosed waits for the notifications channel to be closed.
func requireLiveClosed(t *testing.T, live *surrealdb.LiveQuery) {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case _, ok := <-live.Notifications():
			if !ok {
				return
			}
		case <-timeout:
			t.Fatal("notifications channel not closed within 10s")
		}
	}
}

func TestLive(t *testing.T) {
	db := setupDB(t)
	require.NoError(t, db.AutoMigrate(&LiveUser{}))
	t.Cleanup(func() { db.Exec("REMOVE TABLE IF EXISTS `live_users`") })

	live, err := surrealdb.Live(db, "live_users", surrealdb.LiveOptions{})
	require.NoError(t, err)
	require.NotEmpty(t, live.ID())
	defer live.Close()

	user := LiveUser{Name: "Ann"}
	require.NoError(t, db.Create(&user).Error)
	require.NotNil(t, user.ID)

	n := nextLive(t, live)
	require.Equal(t, surrealdb.LiveCreate, n.Action)
	require.Equal(t, "Ann", n.Result["name"])
	var got LiveUser
	require.NoError(t, n.Decode(&got))
	require.Equal(t, "Ann", got.Name)
	require.NotNil(t, got.ID)
	require.Equal(t, user.ID.String(), got.ID.String())

	require.NoError(t, db.Model(&user).Update("name", "Bob").Error)
	n = nextLive(t, live)
	require.Equal(t, surrealdb.LiveUpdate, n.Action)
	require.Equal(t, "Bob", n.Result["name"])

	require.NoError(t, db.Unscoped().Delete(&user).Error)
	n = nextLive(t, live)
	require.Equal(t, surrealdb.LiveDelete, n.Action)

	require.NoError(t, live.Close())
	requireLiveClosed(t, live)
	require.NoError(t, live.Close(), "Close must be idempotent")

	// The server no longer knows the query: killing it again fails.
	require.Error(t, killRaw(db, live.ID()))

	// Control: the same raw KILL works on a query that is still running.
	other, err := surrealdb.Live(db, "live_users", surrealdb.LiveOptions{})
	require.NoError(t, err)
	require.NoError(t, killRaw(db, other.ID()))
	_ = other.Close() // may fail: the query is already gone
}

// killRaw kills a live query by ID with a raw KILL statement.
func killRaw(db *gorm.DB, id string) error {
	return db.Exec(fmt.Sprintf("KILL u'%s'", id)).Error
}

func TestLiveDiff(t *testing.T) {
	db := setupDB(t)
	require.NoError(t, db.AutoMigrate(&LiveUser{}))
	t.Cleanup(func() { db.Exec("REMOVE TABLE IF EXISTS `live_users`") })

	live, err := surrealdb.Live(db, "live_users", surrealdb.LiveOptions{Diff: true})
	require.NoError(t, err)
	defer live.Close()

	require.NoError(t, db.Create(&LiveUser{Name: "Diff"}).Error)
	n := nextLive(t, live)
	require.Equal(t, surrealdb.LiveCreate, n.Action)
	require.Nil(t, n.Result)
	require.NotEmpty(t, n.Patch)
	var ops []map[string]any
	require.NoError(t, n.Decode(&ops))
	require.Len(t, ops, len(n.Patch))
}

func TestLiveContextCancel(t *testing.T) {
	db := setupDB(t)
	require.NoError(t, db.AutoMigrate(&LiveUser{}))
	t.Cleanup(func() { db.Exec("REMOVE TABLE IF EXISTS `live_users`") })

	ctx, cancel := context.WithCancel(context.Background())
	live, err := surrealdb.Live(db.WithContext(ctx), "live_users", surrealdb.LiveOptions{})
	require.NoError(t, err)

	require.NoError(t, db.Create(&LiveUser{Name: "Before"}).Error)
	require.Equal(t, surrealdb.LiveCreate, nextLive(t, live).Action)

	cancel()
	requireLiveClosed(t, live)
	require.NoError(t, live.Close(), "Close after cancel must not fail")
	require.Error(t, killRaw(db, live.ID()),
		"cancelling the context must kill the query on the server")
}

func TestLiveQueryViaRaw(t *testing.T) {
	// LIVE SELECT via raw query is not reliably supported through GORM's
	// Scan interface because the driver returns a live-query UUID via a
	// different mechanism. Use surrealdb.Live instead.
	t.Skip("LIVE SELECT via raw query is not supported through GORM Scan")
}
