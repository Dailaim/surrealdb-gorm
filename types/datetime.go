package types

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"time"

	"github.com/surrealdb/surrealdb.go/v2/pkg/models"
)

// DateTime wraps time.Time for SurrealDB datetime support.
// It serializes to/from ISO8601 format.
type DateTime struct {
	time.Time
}

func NewDateTime(t time.Time) DateTime {
	return DateTime{Time: t}
}

func (DateTime) GormDataType() string { return "datetime" }

const iso8601Layout = "2006-01-02T15:04:05.000Z"

// text renders the instant in UTC with millisecond precision, or micro- or
// nanosecond precision when the time has them (SurrealDB datetimes are
// nanosecond-precise, so nothing is lost on a round trip).
func (d DateTime) text() string {
	t := d.UTC()
	switch {
	case t.Nanosecond()%int(time.Millisecond) == 0:
		return t.Format(iso8601Layout)
	case t.Nanosecond()%int(time.Microsecond) == 0:
		return t.Format("2006-01-02T15:04:05.000000Z")
	default:
		return t.Format("2006-01-02T15:04:05.000000000Z")
	}
}

func (d DateTime) MarshalJSON() ([]byte, error) {
	return json.Marshal(d.text())
}

func (d *DateTime) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return fmt.Errorf("cannot unmarshal %s into DateTime: %w", string(data), err)
	}
	t, err := parseDateTime(s)
	if err != nil {
		return err
	}
	d.Time = t
	return nil
}

func parseDateTime(s string) (time.Time, error) {
	t, err := time.Parse(iso8601Layout, s)
	if err != nil {
		// RFC 3339 with any fractional precision.
		t, err = time.Parse(time.RFC3339Nano, s)
	}
	return t, err
}

func (d *DateTime) Scan(value interface{}) error {
	if value == nil {
		return nil
	}
	switch v := value.(type) {
	case time.Time:
		d.Time = v
		return nil
	case models.CustomDateTime:
		d.Time = v.Time
		return nil
	case *models.CustomDateTime:
		if v != nil {
			d.Time = v.Time
		}
		return nil
	case models.CustomNil, *models.CustomNil:
		return nil
	case string:
		t, err := parseDateTime(v)
		if err != nil {
			return err
		}
		d.Time = t
		return nil
	case []byte:
		// A JSON-encoded string, as database/sql rows may carry it.
		var s string
		if json.Unmarshal(v, &s) == nil {
			return d.Scan(s)
		}
		return d.Scan(string(v))
	default:
		return fmt.Errorf("cannot scan %T into DateTime", value)
	}
}

func (d DateTime) Value() (driver.Value, error) {
	if d.Time.IsZero() {
		return nil, nil
	}
	return d.text(), nil
}
