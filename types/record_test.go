package types

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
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
		"user:⟨open", "user:⟨a⟩tail", "user:[1,2]", "user:{a:1}", "user:u'0190'",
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
