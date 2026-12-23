package types

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"

	"github.com/surrealdb/surrealdb.go/v2/pkg/models"
)

// UUID is a SurrealDB uuid, held as its text ("0189e0a5-1c3d-7abc-8def-0123456789ab").
// It is written as a native SurrealDB uuid (CBOR tag 37), so a UUID field is a
// `uuid` field and compares equal to rand::uuid() values; an empty UUID is NULL
// and malformed text is refused when the query is sent.
type UUID struct {
	String string
}

func NewUUID(v string) UUID {
	return UUID{String: v}
}

// GormDataType returns "uuid".
func (UUID) GormDataType() string { return "uuid" }

func (u UUID) MarshalJSON() ([]byte, error) {
	return json.Marshal(u.String)
}

func (u *UUID) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return fmt.Errorf("cannot unmarshal %s into UUID: %w", string(data), err)
	}
	u.String = s
	return nil
}

func (u *UUID) Scan(value interface{}) error {
	if value == nil {
		return nil
	}
	switch v := value.(type) {
	case string:
		u.String = v
	case []byte:
		// A JSON-encoded string, as database/sql rows carry the SDK's uuid.
		var s string
		if json.Unmarshal(v, &s) == nil {
			u.String = s
		} else {
			u.String = string(v)
		}
	case models.UUID:
		u.String = v.String()
	case *models.UUID:
		if v != nil {
			u.String = v.String()
		}
	default:
		u.String = fmt.Sprintf("%v", v)
	}
	return nil
}

func (u UUID) Value() (driver.Value, error) {
	if u.String == "" {
		return nil, nil
	}
	return u.String, nil
}
