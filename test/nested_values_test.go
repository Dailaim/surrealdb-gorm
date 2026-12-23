package surrealdb_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	surrealdb "github.com/dailaim/surrealdb-gorm/v2"
	"github.com/dailaim/surrealdb-gorm/v2/models"
	"github.com/dailaim/surrealdb-gorm/v2/types"
)

type TimedEvent struct {
	models.BaseModel
	Name    string        `json:"name"`
	At      time.Time     `json:"at"`
	MaybeAt *time.Time    `json:"maybe_at"`
	Wait    time.Duration `json:"wait"`
}

func (TimedEvent) SchemaFull() bool { return true }

func setupTimedEvents(t *testing.T) time.Time {
	t.Helper()
	db := setupDB(t)
	db.Exec("REMOVE TABLE IF EXISTS timed_events")
	require.NoError(t, db.AutoMigrate(&TimedEvent{}))
	t.Cleanup(func() { db.Exec("REMOVE TABLE IF EXISTS timed_events") })
	now := time.Now().UTC().Truncate(time.Microsecond)
	require.NoError(t, db.Create(&TimedEvent{Name: "a", At: now, Wait: time.Minute}).Error)
	require.NoError(t, db.Create(&TimedEvent{Name: "b", At: now.Add(time.Hour)}).Error)
	return now
}

// SurrealDB 4.0 refuses datetimes sent as text (CBOR tag 0). Values nested in
// maps and slices used to skip ToSDKValue and reach the server that way.
func TestNestedTimeValues(t *testing.T) {
	now := setupTimedEvents(t)
	db := setupDB(t)

	later := now.Add(2 * time.Minute)
	require.NoError(t, db.Exec("UPDATE timed_events MERGE ? WHERE name = ?", map[string]any{"at": later}, "a").Error)

	var e TimedEvent
	require.NoError(t, db.Where("name = ?", "a").First(&e).Error)
	require.True(t, e.At.Equal(later), "at = %v, want %v", e.At, later)

	var out []TimedEvent
	require.NoError(t, db.Where("at IN ?", []time.Time{later, now.Add(time.Hour)}).Find(&out).Error)
	require.Len(t, out, 2)
}

func TestRelateDataWithTime(t *testing.T) {
	db := setupDB(t)
	db.Exec("REMOVE TABLE IF EXISTS nv_person; REMOVE TABLE IF EXISTS nv_knows;")
	t.Cleanup(func() { db.Exec("REMOVE TABLE IF EXISTS nv_person; REMOVE TABLE IF EXISTS nv_knows;") })
	require.NoError(t, db.Exec("DEFINE TABLE nv_person SCHEMALESS; DEFINE TABLE nv_knows SCHEMALESS; CREATE nv_person:a; CREATE nv_person:b;").Error)

	a, _ := types.ParseRecordID("nv_person:a")
	b, _ := types.ParseRecordID("nv_person:b")
	_, err := surrealdb.Relate(db.WithContext(context.Background()), a, "nv_knows", b,
		map[string]any{"since": time.Now(), "tags": []any{time.Now(), "x"}})
	require.NoError(t, err)

	var n int64
	require.NoError(t, db.Raw("SELECT count() FROM nv_knows WHERE type::is_datetime(since) GROUP ALL").Scan(&n).Error)
	require.EqualValues(t, 1, n)
}

// A time.Duration field round-trips, and nil/zero optional fields are accepted
// by a SCHEMAFULL table.
func TestDurationAndOptionalTime(t *testing.T) {
	setupTimedEvents(t)
	db := setupDB(t)

	var e TimedEvent
	require.NoError(t, db.Where("name = ?", "a").First(&e).Error)
	require.Equal(t, time.Minute, e.Wait)
	require.Nil(t, e.MaybeAt)

	var e2 TimedEvent
	require.NoError(t, db.Where("name = ?", "b").First(&e2).Error)
	require.Equal(t, time.Duration(0), e2.Wait)
}
