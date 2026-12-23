package surrealdb_test

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// svPayload is a custom sql.Scanner / driver.Valuer stored as JSON text.
type svPayload struct {
	Name string
	Val  string
}

func (p *svPayload) Scan(v interface{}) error {
	switch x := v.(type) {
	case []byte:
		return json.Unmarshal(x, p)
	case string:
		return json.Unmarshal([]byte(x), p)
	}
	return errors.New("svPayload: unsupported scan source")
}

func (p svPayload) Value() (driver.Value, error) {
	if strings.HasPrefix(p.Val, "x") {
		return nil, errors.New("svPayload: invalid value")
	}
	b, err := json.Marshal(p)
	return string(b), err
}

// svSecret prepends "***" when stored and strips it when scanned.
type svSecret []byte

func (s *svSecret) Scan(v interface{}) error {
	b, ok := v.([]byte)
	if !ok || len(b) < 3 {
		return errors.New("svSecret: bytes expected")
	}
	*s = append((*s)[0:], b[3:]...)
	return nil
}

func (s svSecret) Value() (driver.Value, error) { return append([]byte("***"), s...), nil }

type ScanValuerRow struct {
	ID        uint
	Name      string
	Age       uint
	Note      *string
	Payload   svPayload
	PayloadP  *svPayload
	Secret    svSecret
	Hidden    string `gorm:"->:false;<-:create"`
	ReadOnly  string `gorm:"->"`
	CreatedAt time.Time
}

// TestScanValuerReadPath covers the result decoding (result_scan.go): custom
// sql.Scanner fields get the stored driver value, NONE resets a field, field
// read permissions are honoured, and map destinations get typed values.
func TestScanValuerReadPath(t *testing.T) {
	db := setupDB(t)
	db.Exec("REMOVE TABLE IF EXISTS scan_valuer_rows")
	require.NoError(t, db.AutoMigrate(&ScanValuerRow{}))
	t.Cleanup(func() { db.Exec("REMOVE TABLE IF EXISTS scan_valuer_rows") })

	row := ScanValuerRow{
		Name:     "sv",
		Age:      18,
		Payload:  svPayload{"a", "value1"},
		PayloadP: &svPayload{"b", "value2"},
		Secret:   svSecret("pass"),
		Hidden:   "hidden",
	}
	require.NoError(t, db.Create(&row).Error)
	// The created record is written back decoded, not in its stored form.
	require.Equal(t, svSecret("pass"), row.Secret)

	// Custom Scanner fields (by value and by pointer) read back.
	note := "stale"
	got := ScanValuerRow{Note: &note, Hidden: "untouched"}
	require.NoError(t, db.First(&got, row.ID).Error)
	require.Equal(t, "value1", got.Payload.Val)
	require.NotNil(t, got.PayloadP)
	require.Equal(t, "value2", got.PayloadP.Val)
	require.Equal(t, svSecret("pass"), got.Secret)
	// Note is NONE in the record: SELECT * resets it, as NULL would on SQL.
	require.Nil(t, got.Note)
	// `->:false` is never read.
	require.Equal(t, "untouched", got.Hidden)

	// A Valuer that fails fails the statement.
	err := db.Model(&got).Update("payload", svPayload{"a", "xbad"}).Error
	require.Error(t, err)

	// Map destination, non-pointer, typed by the model's fields.
	m := map[string]interface{}{}
	require.NoError(t, db.Model(&ScanValuerRow{}).Where("name = ?", "sv").First(m).Error)
	require.Equal(t, "sv", m["name"])
	require.Equal(t, uint(18), m["age"])

	// Map destination without a model: database/sql-like values.
	var raw map[string]interface{}
	require.NoError(t, db.Table("scan_valuer_rows").Select("name", "age", "created_at").Where("name = ?", "sv").Find(&raw).Error)
	require.Equal(t, int64(18), raw["age"])
	require.IsType(t, time.Time{}, raw["created_at"])

	// Single-column Scan / Pluck into an sql.Scanner.
	var secrets []svSecret
	require.NoError(t, db.Model(&ScanValuerRow{}).Where("name = ?", "sv").Pluck("secret", &secrets).Error)
	require.Equal(t, []svSecret{svSecret("pass")}, secrets)

	// A raw, unquoted `col IS NULL` condition matches NONE too.
	var n int64
	require.NoError(t, db.Model(&ScanValuerRow{}).Where("note IS NULL AND name = ?", "sv").Count(&n).Error)
	require.Equal(t, int64(1), n)

	// A map created into the integer-keyed table (no model) gets an integer
	// id, so it reads back into the model like every other row.
	require.NoError(t, db.Table("scan_valuer_rows").Create(map[string]interface{}{"name": "from_map", "age": 3}).Error)
	var all []ScanValuerRow
	require.NoError(t, db.Order("id").Find(&all).Error)
	require.Len(t, all, 2)
	require.Equal(t, "from_map", all[1].Name)
	require.NotZero(t, all[1].ID)
}

// TestScanFarFutureDatetime reads a datetime past year 9999 into a struct:
// encoding/json cannot write it, so it must not go through JSON, and a
// decoding failure must never leave an empty struct without an error.
func TestScanFarFutureDatetime(t *testing.T) {
	type FarFutureRow struct {
		ID uint
		At time.Time
	}
	db := setupDB(t)
	db.Exec("REMOVE TABLE IF EXISTS far_future_rows")
	require.NoError(t, db.AutoMigrate(&FarFutureRow{}))
	t.Cleanup(func() { db.Exec("REMOVE TABLE IF EXISTS far_future_rows") })

	at := time.Date(12000, 1, 2, 3, 4, 5, 0, time.UTC)
	row := FarFutureRow{At: at}
	require.NoError(t, db.Create(&row).Error)

	var got FarFutureRow
	require.NoError(t, db.First(&got, row.ID).Error)
	require.Equal(t, row.ID, got.ID)
	require.True(t, at.Equal(got.At), "got %v", got.At)
}
