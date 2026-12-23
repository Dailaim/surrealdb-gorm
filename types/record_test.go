package types

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/surrealdb/surrealdb.go/v2/pkg/models"
)

func TestParseRecordID(t *testing.T) {
	cases := []struct {
		in    string
		table string
		id    any
	}{
		{"user:john", "user", "john"},
		{"user:42", "user", int64(42)},
		{"user:-7", "user", int64(-7)},
		{"user:0abc9", "user", "0abc9"},
		{"user:⟨john-doe⟩", "user", "john-doe"},
		{"user:`john-doe`", "user", "john-doe"},
		{"article:⟨10⟩", "article", "10"},
		{"user:⟨a\\⟩b⟩", "user", "a⟩b"},
		{"⟨my table⟩:x", "my table", "x"},
		{"`my-table`:⟨a:b⟩", "my-table", "a:b"},
		{"year:29878977097987987979232", "year", "29878977097987987979232"},
	}
	for _, c := range cases {
		r, err := ParseRecordID(c.in)
		require.NoError(t, err, c.in)
		require.Equal(t, c.table, r.Table, c.in)
		require.Equal(t, c.id, r.ID, c.in)
	}

	for _, bad := range []string{
		"", "user", "user:", ":x", "user:john-doe", "my-table:x",
		"user:⟨open", "user:⟨a⟩tail", "user:u'0190'", "user:[1,", "user:{a 1}", `user:['\q']`, `user:['\uD83D']`, "user:[1] x",
	} {
		_, err := ParseRecordID(bad)
		require.Error(t, err, bad)
	}
}

func TestRecordIDString(t *testing.T) {
	cases := []struct {
		r    *RecordID
		want string
	}{
		{NewRecordID("user", "john"), "user:john"},
		{NewRecordID("user", "john-doe"), "user:⟨john-doe⟩"},
		{NewRecordID("article", "10"), "article:⟨10⟩"},
		{NewRecordID("article", 10), "article:10"},
		{NewRecordID("article", uint64(10)), "article:10"},
		{NewRecordID("user", "a⟩b"), "user:⟨a\\⟩b⟩"},
		{NewRecordID("user", ""), "user:⟨⟩"},
		{NewRecordID("my-table", "x"), "⟨my-table⟩:x"},
		{NewRecordID("t", []any{"a", int64(2)}), "t:['a', 2]"},
		{NewRecordID("t", map[string]any{"b": "x", "a": true}), "t:{ a: true, b: 'x' }"},
	}
	for _, c := range cases {
		require.Equal(t, c.want, c.r.String())
	}
}

// String and ParseRecordID must round-trip, so the text form the driver emits
// (JSON, String) never turns into a different record.
func TestRecordIDRoundTrip(t *testing.T) {
	for _, r := range []*RecordID{
		NewRecordID("user", "john"),
		NewRecordID("user", "john-doe"),
		NewRecordID("user", "10"),
		NewRecordID("user", int64(10)),
		NewRecordID("user", "a⟩b\\c"),
		NewRecordID("my table", "x y"),
		NewRecordID("t", []any{int64(1), "a", []any{2.5, true}}),
		NewRecordID("t", map[string]any{"a": int64(1), "b c": "x'y"}),
		NewRecordID("t", mustUUIDKey("0189e0a5-1c3d-7abc-8def-0123456789ab")),
		NewRecordID("t", []any{"añ\t\"'\\"}),
	} {
		back, err := ParseRecordID(r.String())
		require.NoError(t, err, r.String())
		require.Equal(t, r, back)

		b, err := json.Marshal(r)
		require.NoError(t, err)
		var fromJSON RecordID
		require.NoError(t, json.Unmarshal(b, &fromJSON))
		require.Equal(t, *r, fromJSON)
	}
}

func TestMustRecordID(t *testing.T) {
	require.Equal(t, NewRecordID("user", "john-doe"), MustRecordID("user:⟨john-doe⟩"))
	require.Panics(t, func() { MustRecordID("user:john-doe") })
}

func mustUUIDKey(s string) models.UUID {
	u, err := parseUUID(s)
	if err != nil {
		panic(err)
	}
	return u
}

// Regression: array, object and uuid ids (which RecordID.String prints) did
// not parse back, so a record id read through database/sql rows failed; and
// SurrealQL string escapes inside them are SurrealDB's, not "\x means x".
func TestParseRecordIDCompositeKeys(t *testing.T) {
	r, err := ParseRecordID(`person:["a\u{1F600}\t\"", 1, -2, 1.5f, { a: 1, 'b c': NONE }]`)
	require.NoError(t, err)
	require.Equal(t, []any{"a😀\t\"", int64(1), int64(-2), 1.5, map[string]any{"a": int64(1), "b c": nil}}, r.ID)

	r, err = ParseRecordID("person:u'0189e0a5-1c3d-7abc-8def-0123456789ab'")
	require.NoError(t, err)
	require.Equal(t, mustUUIDKey("0189e0a5-1c3d-7abc-8def-0123456789ab"), r.ID)
}

// Regression: a record id that went through encoding/json in the SDK's
// {"Table","ID"} shape came back with float64 keys (person:1f).
func TestRecordIDUnmarshalJSONKeepsIntegerKeys(t *testing.T) {
	var r RecordID
	require.NoError(t, json.Unmarshal([]byte(`{"Table":"person","ID":[1,{"a":2},1.5]}`), &r))
	require.Equal(t, []any{int64(1), map[string]any{"a": int64(2)}, 1.5}, r.ID)
	require.Equal(t, "person:[1, { a: 2 }, 1.5f]", r.String())
}
