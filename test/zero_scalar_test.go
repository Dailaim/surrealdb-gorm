package surrealdb_test

import (
	"context"
	"testing"
	"time"

	driver "github.com/dailaim/surrealdb-gorm/v2"
	"github.com/dailaim/surrealdb-gorm/v2/types"
	"github.com/stretchr/testify/require"
	surrealdb "github.com/surrealdb/surrealdb.go/v2"
	"github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ZeroScalar holds the driver's struct-typed scalars. Their zero values are
// real values (0s, 0dec), stored like a zero int; a nil pointer stays unset.
type ZeroScalar struct {
	ID      uint   `gorm:"primaryKey"`
	Name    string `json:"name"`
	Dur     types.Duration
	Dec     types.Decimal
	PDur    *types.Duration
	PDec    *types.Decimal
	DefDur  types.Duration `gorm:"default:1h"`
	Counter int
}

// zeroScalarStored reports, for the record with id, which of the fields the
// server holds as a zero duration / decimal, and whether the nil pointers
// and the defaulted field are unset.
func zeroScalarStored(t *testing.T, db *gorm.DB, id uint) map[string]any {
	t.Helper()
	conn := driver.DialectorOf(db).Conn
	res, err := surrealdb.Query[map[string]any](context.Background(), conn,
		"SELECT dur = 0s AS dur, dec = 0dec AS dec, p_dur, p_dec, def_dur FROM ONLY $id",
		map[string]any{"id": models.NewRecordID("zero_scalars", int64(id))})
	require.NoError(t, err)
	return (*res)[0].Result
}

func TestZeroDurationDecimalStored(t *testing.T) {
	db := setupDB(t)
	db.Exec("REMOVE TABLE IF EXISTS zero_scalars")
	require.NoError(t, db.AutoMigrate(&ZeroScalar{}))
	t.Cleanup(func() { db.Exec("REMOVE TABLE IF EXISTS zero_scalars") })

	zd, zdec := types.Duration{}, types.Decimal{}
	checkZero := func(t *testing.T, id uint, ptrsSet bool) {
		t.Helper()
		got := zeroScalarStored(t, db, id)
		require.Equal(t, true, got["dur"], "zero Duration stored as 0s: %#v", got)
		require.Equal(t, true, got["dec"], "zero Decimal stored as 0dec: %#v", got)
		if ptrsSet {
			require.NotNil(t, got["p_dur"], "non-nil *Duration to zero is stored")
			require.NotNil(t, got["p_dec"], "non-nil *Decimal to zero is stored")
		} else {
			require.Nil(t, got["p_dur"], "nil *Duration stays unset")
			require.Nil(t, got["p_dec"], "nil *Decimal stays unset")
		}
		// A zero field with a `default:` tag is left to the schema default.
		require.NotNil(t, got["def_dur"], "default applies: %#v", got)
		var back ZeroScalar
		require.NoError(t, db.First(&back, id).Error)
		require.Zero(t, back.Dur.Duration)
		require.True(t, back.Dec.IsZero())
		require.Equal(t, time.Hour, back.DefDur.Duration)
		if ptrsSet {
			require.NotNil(t, back.PDur)
			require.Zero(t, back.PDur.Duration)
			require.NotNil(t, back.PDec)
			require.True(t, back.PDec.IsZero())
		} else {
			require.Nil(t, back.PDur)
			require.Nil(t, back.PDec)
		}
	}

	t.Run("Create", func(t *testing.T) {
		r := ZeroScalar{Name: "one"}
		require.NoError(t, db.Create(&r).Error)
		checkZero(t, r.ID, false)
		p := ZeroScalar{Name: "ptr", PDur: &zd, PDec: &zdec}
		require.NoError(t, db.Create(&p).Error)
		checkZero(t, p.ID, true)
	})

	t.Run("CreateSlice", func(t *testing.T) {
		rs := []ZeroScalar{{Name: "s1"}, {Name: "s2", PDur: &zd, PDec: &zdec}}
		require.NoError(t, db.Create(&rs).Error)
		checkZero(t, rs[0].ID, false)
		checkZero(t, rs[1].ID, true)
	})

	t.Run("CreateMany", func(t *testing.T) {
		rs := []ZeroScalar{{ID: 9001, Name: "m1"}, {ID: 9002, Name: "m2", PDur: &zd, PDec: &zdec}}
		require.NoError(t, driver.CreateMany(db, &rs))
		got := zeroScalarStored(t, db, 9001)
		require.Equal(t, true, got["dur"], "%#v", got)
		require.Equal(t, true, got["dec"], "%#v", got)
		require.Nil(t, got["p_dur"])
		require.NotNil(t, got["def_dur"], "default applies: %#v", got)
		got = zeroScalarStored(t, db, 9002)
		require.NotNil(t, got["p_dur"])
		require.NotNil(t, got["p_dec"])
	})

	t.Run("SaveAndUpsertOverwriteWithZero", func(t *testing.T) {
		r := ZeroScalar{Name: "save", Dur: types.Duration{Duration: time.Minute}, Dec: mustDecimal(t, "2.5")}
		require.NoError(t, db.Create(&r).Error)
		r.Dur, r.Dec = types.Duration{}, types.Decimal{}
		require.NoError(t, db.Save(&r).Error)
		got := zeroScalarStored(t, db, r.ID)
		require.Equal(t, true, got["dur"], "Save writes zero Duration: %#v", got)
		require.Equal(t, true, got["dec"], "Save writes zero Decimal: %#v", got)

		u := ZeroScalar{Name: "upsert", Dur: types.Duration{Duration: time.Minute}, Dec: mustDecimal(t, "2.5")}
		require.NoError(t, db.Create(&u).Error)
		u.Dur, u.Dec = types.Duration{}, types.Decimal{}
		require.NoError(t, db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&u).Error)
		got = zeroScalarStored(t, db, u.ID)
		require.Equal(t, true, got["dur"], "upsert writes zero Duration: %#v", got)
		require.Equal(t, true, got["dec"], "upsert writes zero Decimal: %#v", got)

		m := ZeroScalar{Name: "map", Dur: types.Duration{Duration: time.Minute}, Dec: mustDecimal(t, "2.5")}
		require.NoError(t, db.Create(&m).Error)
		require.NoError(t, db.Model(&m).Updates(map[string]any{"dur": types.Duration{}, "dec": types.Decimal{}}).Error)
		got = zeroScalarStored(t, db, m.ID)
		require.Equal(t, true, got["dur"], "Updates(map) writes zero Duration: %#v", got)
		require.Equal(t, true, got["dec"], "Updates(map) writes zero Decimal: %#v", got)
	})

	t.Run("OldNoneRowsReadAsZero", func(t *testing.T) {
		require.NoError(t, db.Exec("CREATE zero_scalars:7001 SET id = 7001, name = 'old', counter = 0").Error)
		var back ZeroScalar
		require.NoError(t, db.First(&back, 7001).Error)
		require.Zero(t, back.Dur.Duration)
		require.True(t, back.Dec.IsZero())
		require.Nil(t, back.PDur)
		require.Nil(t, back.PDec)
	})
}
