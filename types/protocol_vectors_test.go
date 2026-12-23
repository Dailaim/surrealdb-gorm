package types_test

// SurrealDB's cross-SDK CBOR conformance vectors (surrealdb-protocol
// spec/vectors, vendored in internal/cborvectors), run against the driver's
// types. For every vector whose value has a driver type:
//
//   - write: ToSDKValue(driver value), encoded by the SDK codec the driver's
//     connection uses, must be exactly the server's own bytes, and pass the
//     strict wire check (cborvectors.ValidateWire);
//   - read-json: the vector decoded by the SDK into an interface, then
//     JSON-marshalled and unmarshalled into the driver type, as the query
//     executor does with result rows, must give the vector's value;
//   - read-scan: Scan of the SDK-decoded value must give it too.
//
// Reject vectors: the driver must never write their encoding
// (TestProtocolRejectVectorsNeverWritten). The database/sql and Pluck paths
// are covered by the root package's protocol_vectors_internal_test.go.

import (
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/dailaim/surrealdb-gorm/v2/internal/cborvectors"
	"github.com/dailaim/surrealdb-gorm/v2/types"
	"github.com/fxamacker/cbor/v2"
	"github.com/surrealdb/surrealdb.go/v2/surrealcbor"
)

type wireFormat struct {
	name  string
	codec *surrealcbor.Codec
}

func wireFormats() []wireFormat {
	return []wireFormat{{"cbor", surrealcbor.New()}, {"cbor.2", surrealcbor.NewV2()}}
}

// vectorsFor returns the vectors that hold for a format: cbor.yaml's, plus
// cbor2.yaml's under cbor.2.
func vectorsFor(t *testing.T, format string) []cborvectors.Vector {
	var out []cborvectors.Vector
	for _, v := range cborvectors.Load(t, "cbor.yaml") {
		if v.HoldsFor(format) {
			out = append(out, v)
		}
	}
	if format == "cbor.2" {
		out = append(out, cborvectors.Load(t, "cbor2.yaml")...)
	}
	return out
}

// knownGaps lists the checks the driver does not pass, keyed
// "<vector>/<case>/<check>" (or "<format>:<vector>/<case>/<check>" for one
// format), with why. A listed check that starts passing fails the test, so
// the list stays true.
var knownGaps = map[string]string{
	// Go's zero time is the driver's "unset" (DateTime.Value is NULL for it)
	// and the SDK's CustomDateTime writes it as NONE, so the instant
	// 0001-01-01T00:00:00Z itself cannot be written.
	"datetime-year-one/DateTime/write":  goZeroTime,
	"datetime-year-one/time.Time/write": goZeroTime,
	"datetime-year-one/DeletedAt/write": goZeroTime,
	// encoding/json cannot write a year past 9999 (time.Time.MarshalJSON), so
	// the executor's JSON round trip of result rows cannot carry SurrealDB's
	// date/timestamp "infinity" (+262142-12-31). Scan, and database/sql rows,
	// do read it.
	"cbor:date-infinity-widens-to-datetime/DateTime/read-json":       jsonYear,
	"cbor:date-infinity-widens-to-datetime/time.Time/read-json":      jsonYear,
	"cbor:date-infinity-widens-to-datetime/DeletedAt/read-json":      jsonYear,
	"cbor:timestamp-infinity-widens-to-datetime/DateTime/read-json":  jsonYear,
	"cbor:timestamp-infinity-widens-to-datetime/time.Time/read-json": jsonYear,
	"cbor:timestamp-infinity-widens-to-datetime/DeletedAt/read-json": jsonYear,
	// The SDK decodes durations into time.Duration's int64 nanoseconds.
	"duration-u64-seconds/Duration/read-json": "the SDK decodes durations into int64 nanoseconds, which cannot hold u64 seconds",
	"duration-u64-seconds/Duration/read-scan": "the SDK decodes durations into int64 nanoseconds, which cannot hold u64 seconds",
	// Decode-only vectors: input the server accepts but never sends.
	"geometry-point-integer-coordinates/GeometryPoint/read-json": "the SDK does not decode integer point coordinates (the server never sends them)",
	"geometry-point-integer-coordinates/GeometryPoint/read-scan": "the SDK does not decode integer point coordinates (the server never sends them)",
	"geometry-polygon-unclosed-ring/GeometryPolygon/read-json":   "rings are kept as given; the server closes an open ring (and never sends one)",
	"geometry-polygon-unclosed-ring/GeometryPolygon/read-scan":   "rings are kept as given; the server closes an open ring (and never sends one)",
	// A uuid key turns into its text in the SDK model's JSON ({"Table":"person",
	// "ID":"0189..."}), the same JSON as a string key: the executor's JSON
	// round trip cannot tell person:u'…' from person:⟨…⟩. Scan, and
	// database/sql rows (RecordID text form), keep it.
	"record-id-uuid-key/RecordID/read-json": "the executor's JSON round trip of an SDK record id cannot tell a uuid key from a string key",
}

const (
	goZeroTime = "0001-01-01T00:00:00Z is Go's zero time, which the driver and the SDK's CustomDateTime write as NONE (unset)"
	jsonYear   = "encoding/json (time.Time.MarshalJSON) cannot write years past 9999, which the executor's JSON round trip of rows needs"
)

func init() {
	// The string form of a record id (tag 8 around SurrealQL text) is input
	// the server accepts but never sends, and the SDK does not decode it; the
	// driver's ParseRecordID is checked against the same text in
	// TestProtocolRecordIDStringForms.
	for _, name := range []string{
		"record-id-string-form", "record-id-string-form-int-key", "record-id-string-form-array-key",
		"record-id-string-form-object-key", "record-id-string-form-uuid-key", "record-id-string-form-escapes",
		"record-id-string-form-escaped-table", "record-id-string-form-backtick-table", "record-id-string-form-digits-past-i64",
	} {
		knownGaps[name+"/RecordID/read-json"] = "the SDK does not decode string-form record ids (tag 8 around text)"
		knownGaps[name+"/RecordID/read-scan"] = "the SDK does not decode string-form record ids (tag 8 around text)"
	}
}

// TestProtocolRecordIDStringForms runs ParseRecordID on the SurrealQL text of
// the string-form record id vectors (tag 8 around text): the decode vectors
// must parse to their value, the reject vectors must fail.
func TestProtocolRecordIDStringForms(t *testing.T) {
	n := 0
	for _, v := range cborvectors.Load(t, "cbor.yaml") {
		var tag cbor.Tag
		if cbor.Unmarshal(v.Bytes(t), &tag) != nil || tag.Number != 8 {
			continue
		}
		text, ok := tag.Content.(string)
		if !ok {
			continue
		}
		n++
		t.Run(v.Name, func(t *testing.T) {
			got, err := types.ParseRecordID(text)
			if v.Kind == "reject" {
				if err == nil {
					t.Errorf("ParseRecordID(%q) = %s, want an error", text, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseRecordID(%q): %v", text, err)
			}
			cases, why := cborvectors.Cases(v.Value)
			if len(cases) != 1 {
				t.Fatalf("no RecordID case: %s", why)
			}
			if err := cases[0].Check(got); err != nil {
				t.Errorf("ParseRecordID(%q): %v", text, err)
			}
		})
	}
	if n == 0 {
		t.Fatal("no string-form record id vectors found")
	}
}

func gap(format, key string) (string, bool) {
	if r, ok := knownGaps[format+":"+key]; ok {
		return r, true
	}
	r, ok := knownGaps[key]
	return r, ok
}

func runCheck(t *testing.T, format, key string, check func() error) {
	t.Helper()
	name := key[strings.LastIndex(key, "/")+1:]
	t.Run(name, func(t *testing.T) {
		err := check()
		reason, known := gap(format, key)
		switch {
		case err != nil && known:
			t.Skipf("known gap: %s (%v)", reason, err)
		case err != nil:
			t.Error(err)
		case known:
			t.Errorf("passes now: remove %q from knownGaps", key)
		}
	})
}

func TestProtocolVectors(t *testing.T) {
	stats.exact, stats.equivalent = 0, 0
	defer func() {
		t.Logf("write checks: %d byte-exact, %d same value in another encoding", stats.exact, stats.equivalent)
	}()
	for _, f := range wireFormats() {
		t.Run(f.name, func(t *testing.T) {
			for _, v := range vectorsFor(t, f.name) {
				if v.Kind == "reject" {
					continue
				}
				t.Run(v.Name, func(t *testing.T) { runVector(t, f, v) })
			}
		})
	}
}

func runVector(t *testing.T, f wireFormat, v cborvectors.Vector) {
	cases, why := cborvectors.Cases(v.Value)
	if len(cases) == 0 {
		t.Skipf("no driver type: %s", why)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			prefix := v.Name + "/" + c.Name + "/"
			if c.Write != nil {
				runCheck(t, f.name, prefix+"write", func() error { return checkWrite(t, f, v, c) })
			} else if c.WriteGap != "" {
				t.Logf("write not applicable: %s", c.WriteGap)
			}
			if c.New == nil {
				return
			}
			runCheck(t, f.name, prefix+"read-json", func() error {
				got, err := decodeAny(t, f, v)
				if err != nil {
					return err
				}
				b, err := json.Marshal(got)
				if err != nil {
					return errorf("json.Marshal of the decoded %T: %v", got, err)
				}
				p := c.New()
				if err := json.Unmarshal(b, p); err != nil {
					return errorf("json.Unmarshal(%s) into %T: %v", b, p, err)
				}
				return c.Check(p)
			})
			if _, ok := c.New().(sql.Scanner); ok {
				runCheck(t, f.name, prefix+"read-scan", func() error {
					got, err := decodeAny(t, f, v)
					if err != nil {
						return err
					}
					p := c.New()
					if err := p.(sql.Scanner).Scan(got); err != nil {
						return errorf("Scan(%#v): %v", got, err)
					}
					return c.Check(p)
				})
			}
		})
	}
}

func decodeAny(t *testing.T, f wireFormat, v cborvectors.Vector) (any, error) {
	var got any
	if err := f.codec.Unmarshal(v.Bytes(t), &got); err != nil {
		return nil, errorf("SDK decode: %v", err)
	}
	return got, nil
}

func checkWrite(t *testing.T, f wireFormat, v cborvectors.Vector, c cborvectors.Case) error {
	sdk := types.ToSDKValue(c.Write)
	enc, err := f.codec.Marshal(sdk)
	if err != nil {
		return errorf("encode %T (ToSDKValue %T): %v", c.Write, sdk, err)
	}
	if err := cborvectors.ValidateWire(enc, f.name); err != nil {
		return errorf("wrote %x, which SurrealDB refuses: %v", enc, err)
	}
	want := v.ServerBytes(t)
	if hex.EncodeToString(enc) == hex.EncodeToString(want) {
		stats.exact++
		return nil
	}
	// Byte-exact output is recommended, not required (spec/README.md): the
	// SDK writes every float64 as a double and map keys in Go's map order,
	// which the server reads as the same value. Anything else is a mismatch.
	if sameItem(enc, want) {
		stats.equivalent++
		t.Logf("wrote %x, the same value as the server's %x in another encoding (float width or map order)", enc, want)
		return nil
	}
	return errorf("wrote %x, server sends %x", enc, want)
}

// stats counts write checks that matched the server's bytes exactly, or as
// the same value in another encoding.
var stats struct{ exact, equivalent int }

// sameItem reports whether two CBOR items are the same value up to float
// width and map key order: both are re-encoded in Core Deterministic form
// (RFC 8949 4.2.1), which uses the shortest exact float and sorts keys.
func sameItem(a, b []byte) bool {
	enc, err := cbor.CoreDetEncOptions().EncMode()
	if err != nil {
		return false
	}
	norm := func(data []byte) []byte {
		var v any
		if cbor.Unmarshal(data, &v) != nil {
			return nil
		}
		out, err := enc.Marshal(v)
		if err != nil {
			return nil
		}
		return out
	}
	na, nb := norm(a), norm(b)
	return na != nil && hex.EncodeToString(na) == hex.EncodeToString(nb)
}

type checkError string

func (e checkError) Error() string { return string(e) }

func errorf(format string, a ...any) error {
	return checkError(fmt.Sprintf(format, a...))
}

// TestProtocolWireValidator checks cborvectors.ValidateWire against the
// vectors themselves: it must accept what the server sends and refuse every
// plain-cbor reject vector.
func TestProtocolWireValidator(t *testing.T) {
	for _, f := range wireFormats() {
		t.Run(f.name, func(t *testing.T) {
			for _, v := range vectorsFor(t, f.name) {
				err := cborvectors.ValidateWire(v.Bytes(t), f.name)
				switch v.Kind {
				case "canonical":
					if err != nil {
						t.Errorf("%s: refuses the server's bytes %s: %v", v.Name, v.CBOR, err)
					}
					if err := cborvectors.ValidateWire(v.ServerBytes(t), f.name); err != nil {
						t.Errorf("%s: %v", v.Name, err)
					}
				case "decode":
					if err := cborvectors.ValidateWire(v.ServerBytes(t), f.name); err != nil {
						t.Errorf("%s: refuses the server's canonical bytes %s: %v", v.Name, v.Canonical, err)
					}
				case "reject":
					if err == nil && !isCBOR2Content(v) {
						t.Errorf("%s: accepts %s (%s)", v.Name, v.CBOR, v.Diag)
					}
				}
			}
		})
	}
}

// isCBOR2Content reports reject vectors about the content of cbor.2's own
// tags (sized numbers, date, time, ...), which ValidateWire does not model:
// the driver never writes those tags itself.
func isCBOR2Content(v cborvectors.Vector) bool { return v.File == "cbor2.yaml" }

// rejectAttempt is how an application could try to produce a reject vector's
// encoding through the driver. build returns the driver value to write, or
// an error when the driver already refuses to build it. mustRefuse marks the
// values the driver has to refuse outright: anything else it could send would
// silently be a different value.
type rejectAttempt struct {
	build      func() (any, error)
	mustRefuse bool
	note       string // why the vector cannot be reached through driver types
}

func val(v any) func() (any, error) { return func() (any, error) { return v, nil } }

func scanErr(dst sql.Scanner, src any) func() (any, error) {
	return func() (any, error) {
		if err := dst.Scan(src); err != nil {
			return nil, err
		}
		return dst, nil
	}
}

func mustDecimal(s string) func() (any, error) {
	return func() (any, error) { return types.NewDecimal(s) }
}

var epoch = time.Unix(0, 0).UTC()

var rejectAttempts = map[string]rejectAttempt{
	"reject-uuid-string-tag-9":                            {build: val(types.NewUUID("0189e0a5-1c3d-7abc-8def-0123456789ab"))},
	"reject-uuid-bad-string":                              {build: val(types.NewUUID("not-a-uuid")), mustRefuse: true},
	"reject-uuid-wrong-length":                            {build: val(types.NewUUID("000102030405060708090a0b0c0d0e")), mustRefuse: true},
	"reject-datetime-string-tag-0":                        {build: val(types.NewDateTime(time.Date(2024, 2, 29, 12, 34, 56, 123456789, time.UTC)))},
	"reject-datetime-one-element":                         {build: val(types.NewDateTime(epoch))},
	"reject-datetime-negative-nanoseconds":                {build: val(types.NewDateTime(epoch.Add(-time.Nanosecond)))},
	"reject-datetime-after-chrono-max":                    {build: val(types.NewDateTime(time.Unix(8210266876800, 0))), mustRefuse: true},
	"reject-datetime-before-chrono-min":                   {build: val(types.NewDateTime(time.Unix(-8334601228801, 0))), mustRefuse: true},
	"reject-datetime-seconds-beyond-i64":                  {build: val(types.NewDateTime(time.Unix(math.MaxInt64/2, 0))), mustRefuse: true},
	"reject-datetime-string-after-chrono-max":             {build: val(time.Date(270000, 1, 1, 0, 0, 0, 0, time.UTC)), mustRefuse: true},
	"reject-datetime-impossible-date":                     {build: scanErr(&types.DateTime{}, "2023-02-29T00:00:00Z"), mustRefuse: true},
	"reject-datetime-bad-string":                          {build: scanErr(&types.DateTime{}, "not a date"), mustRefuse: true},
	"reject-duration-string-tag-13":                       {build: val(types.Duration{Duration: 90 * time.Minute})},
	"reject-duration-negative-seconds":                    {build: val(types.Duration{Duration: -time.Second}), mustRefuse: true},
	"reject-duration-negative-nanoseconds":                {build: val(types.Duration{Duration: -time.Nanosecond}), mustRefuse: true},
	"reject-duration-three-elements":                      {build: val(types.Duration{Duration: time.Second + 2})},
	"reject-duration-string-beyond-u64":                   {build: val(types.Duration{Duration: math.MaxInt64})},
	"reject-duration-string-nanoseconds-carry-beyond-u64": {build: val(types.Duration{Duration: math.MaxInt64})},
	"reject-duration-bad-string":                          {build: scanErr(&types.Duration{}, "1x"), mustRefuse: true},
	"reject-record-id-string-form-unknown-escape":         {build: val(types.NewRecordID("person", []any{`\q`}))},
	"reject-record-id-string-form-surrogate-escape": {build: val(types.NewRecordID("person", []any{"\U0001F600"})),
		note: "a Go string cannot hold a lone surrogate as valid UTF-8; record ids are always sent in array form"},
	"reject-record-id-uuid-string-key":        {build: val(types.NewRecordID("person", types.NewUUID("0189e0a5-1c3d-7abc-8def-0123456789ab")))},
	"reject-record-id-one-element":            {build: val(types.NewRecordID("person", nil)), mustRefuse: true},
	"reject-record-id-three-elements":         {build: val(types.NewRecordID("person", []any{1, 2})), note: "models.RecordID always encodes [table, key]"},
	"reject-record-id-bool-key":               {build: val(types.NewRecordID("person", true)), mustRefuse: true},
	"reject-record-id-float-key":              {build: val(types.NewRecordID("person", 1.5)), mustRefuse: true},
	"reject-record-id-decimal-key":            {build: func() (any, error) { d, err := types.NewDecimal("1.5"); return types.NewRecordID("person", d), err }, mustRefuse: true},
	"reject-record-id-range-bool-bound":       {note: "record id ranges have no driver type"},
	"reject-range-one-bound":                  {note: "ranges have no driver type"},
	"reject-range-untagged-bound":             {note: "ranges have no driver type"},
	"reject-file-one-element":                 {build: val(types.File{Bucket: "bucket"})},
	"reject-file-non-string-key":              {build: val(types.NewFile("bucket", "1")), note: "File.Key is a string"},
	"reject-decimal-not-a-number":             {build: mustDecimal("abc"), mustRefuse: true},
	"reject-decimal-beyond-96-bits":           {build: mustDecimal("79228162514264337593543950336"), mustRefuse: true},
	"reject-decimal-surrounding-whitespace":   {build: mustDecimal(" 1.5 "), mustRefuse: true},
	"reject-decimal-trailing-whitespace":      {build: mustDecimal("1.5 "), mustRefuse: true},
	"reject-decimal-mantissa-beyond-96-bits":  {build: mustDecimal("7922816251426433759354395033.6"), mustRefuse: true},
	"reject-decimal-scale-beyond-28":          {build: mustDecimal("0.00000000000000000000000000001"), mustRefuse: true},
	"reject-polygon-empty":                    {build: val(types.NewGeometryPolygon([][][]float64{})), mustRefuse: true},
	"reject-point-one-coordinate":             {build: val(types.GeometryPoint{Type: "Point", Coordinates: []float64{1}}), mustRefuse: true},
	"reject-object-integer-key":               {build: val(map[int]any{1: 2}), mustRefuse: true},
	"reject-object-duplicate-key":             {build: val(map[string]any{"a": 1}), note: "Go maps cannot repeat a key"},
	"reject-none-with-payload":                {build: val(types.DeletedAt{})},
	"reject-int-beyond-i64":                   {build: val(uint64(math.MaxUint64))},
	"reject-indefinite-text-split-code-point": {build: val("¢"), note: "the encoder writes definite lengths only"},
	"reject-indefinite-text-with-bytes-chunk": {build: val("x"), note: "the encoder writes definite lengths only"},
	"reject-tag-future":                       {note: "tag 15 is reserved; no driver type writes it"},
	"reject-tag-binary-decimal":               {build: mustDecimal("0"), note: "decimals are always tag 10 text"},
	"reject-shaped-block-malformed":           {note: "the shaped format is not used"},
	"reject-unknown-tag":                      {note: "no driver type writes an unknown tag"},
	"reject-sized-i8-in-plain-cbor":           {build: val(int8(1))},
	"reject-sized-u8-in-plain-cbor":           {build: val(uint8(1))},
	"reject-sized-i16-in-plain-cbor":          {build: val(int16(1))},
	"reject-sized-u16-in-plain-cbor":          {build: val(uint16(1))},
	"reject-sized-i32-in-plain-cbor":          {build: val(int32(1))},
	"reject-sized-u32-in-plain-cbor":          {build: val(uint32(1))},
	"reject-sized-u64-in-plain-cbor":          {build: val(uint64(math.MaxUint64))},
	"reject-sized-f16-in-plain-cbor":          {build: val(float32(1.5))},
	"reject-sized-f32-in-plain-cbor":          {build: val(float32(2.5))},
	"reject-date-in-plain-cbor":               {build: val(types.NewDateTime(epoch))},
	"reject-time-in-plain-cbor":               {build: val(types.Duration{})},
	"reject-timestamp-in-plain-cbor":          {build: val(types.NewDateTime(epoch))},
	"reject-interval-in-plain-cbor":           {build: val("PT0S")},
	"reject-bigdecimal-in-plain-cbor":         {build: mustDecimal("1e40"), mustRefuse: true},
	"reject-regex-in-plain-cbor":              {build: val(types.NewRegex("a.*", ""))},
}

// TestProtocolRejectVectorsNeverWritten tries to produce each reject
// vector's encoding through the driver's types and checks that whatever the
// driver writes is valid on SurrealDB's strict wire, or that it refuses.
func TestProtocolRejectVectorsNeverWritten(t *testing.T) {
	for _, f := range wireFormats() {
		t.Run(f.name, func(t *testing.T) {
			for _, v := range vectorsFor(t, f.name) {
				if v.Kind != "reject" {
					continue
				}
				t.Run(v.Name, func(t *testing.T) {
					a, ok := rejectAttempts[v.Name]
					if !ok {
						if isCBOR2Content(v) {
							t.Skip("content of a cbor.2 tag: driver types never write cbor.2's own tags")
						}
						t.Fatalf("reject vector %s is not classified in rejectAttempts", v.Name)
					}
					if a.build == nil {
						t.Skip(a.note)
					}
					value, err := a.build()
					if err != nil {
						return // refused while building
					}
					sdk := types.ToSDKValue(value)
					enc, err := f.codec.Marshal(sdk)
					if err != nil {
						return // refused while encoding
					}
					if a.mustRefuse {
						t.Errorf("wrote %x for %#v; it must be refused", enc, value)
					}
					if err := cborvectors.ValidateWire(enc, f.name); err != nil {
						t.Errorf("wrote %x for %#v, which SurrealDB refuses: %v", enc, value, err)
					}
				})
			}
		})
	}
}
