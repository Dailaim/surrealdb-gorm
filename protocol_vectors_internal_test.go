package surrealdb

// The read paths of the executor and the database/sql layer, run against
// SurrealDB's cross-SDK CBOR conformance vectors (see
// types/protocol_vectors_test.go for the write path and the JSON round trip):
//
//   - sql-rows: the vector decoded by the SDK, through toDriverValue (what
//     sdRows.Next hands database/sql), then Scan into the driver type;
//   - pluck: pluckValue, which Pluck/Scan into a slice of driver types uses.

import (
	stdsql "database/sql"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dailaim/surrealdb-gorm/v2/internal/cborvectors"
	"github.com/surrealdb/surrealdb.go/v2/surrealcbor"
)

// protocolReadGaps lists the vectors the SDK itself cannot decode (and so no
// driver path reads), keyed by vector name prefix, with why.
var protocolReadGaps = map[string]string{
	"record-id-string-form":              "the SDK does not decode string-form record ids (tag 8 around text); the server never sends them",
	"duration-u64-seconds":               "the SDK decodes durations into int64 nanoseconds, which cannot hold u64 seconds",
	"geometry-point-integer-coordinates": "the SDK does not decode integer point coordinates (the server never sends them)",
	"geometry-polygon-unclosed-ring":     "rings are kept as given; the server closes an open ring (and never sends one)",
}

// protocolPathGaps lists single read paths that cannot carry a vector, keyed
// "<vector name prefix>|<path>".
var protocolPathGaps = map[string]string{
	// pluckValue goes through encoding/json, like the executor's rows.
	"record-id-uuid-key|pluck":                    "a JSON round trip of an SDK record id cannot tell a uuid key from a string key",
	"date-infinity-widens-to-datetime|pluck":      "encoding/json cannot write years past 9999",
	"timestamp-infinity-widens-to-datetime|pluck": "encoding/json cannot write years past 9999",
}

func protocolPathGap(name, path string) (string, bool) {
	for key, why := range protocolPathGaps {
		prefix, p, _ := strings.Cut(key, "|")
		if p == path && strings.HasPrefix(name, prefix) {
			return why, true
		}
	}
	return "", false
}

func protocolReadGap(name string) (string, bool) {
	for prefix, why := range protocolReadGaps {
		if strings.HasPrefix(name, prefix) {
			return why, true
		}
	}
	return "", false
}

func TestProtocolVectorsReadPaths(t *testing.T) {
	formats := []struct {
		name  string
		codec *surrealcbor.Codec
	}{{"cbor", surrealcbor.New()}, {"cbor.2", surrealcbor.NewV2()}}
	for _, f := range formats {
		t.Run(f.name, func(t *testing.T) {
			vectors := cborvectors.Load(t, "cbor.yaml")
			if f.name == "cbor.2" {
				vectors = append(vectors, cborvectors.Load(t, "cbor2.yaml")...)
			}
			for _, v := range vectors {
				if v.Kind == "reject" || !v.HoldsFor(f.name) {
					continue
				}
				cases, _ := cborvectors.Cases(v.Value)
				for _, c := range cases {
					if c.New == nil {
						continue
					}
					t.Run(v.Name+"/"+c.Name, func(t *testing.T) {
						var got any
						err := f.codec.Unmarshal(v.Bytes(t), &got)
						why, known := protocolReadGap(v.Name)
						if err != nil {
							if known {
								t.Skipf("known gap: %s (%v)", why, err)
							}
							t.Fatalf("SDK decode: %v", err)
						}
						errs := readPaths(got, c)
						for _, path := range []string{"sql-rows", "pluck"} {
							pw, pathKnown := protocolPathGap(v.Name, path)
							if !pathKnown {
								continue
							}
							failed := false
							kept := errs[:0]
							for _, e := range errs {
								if strings.HasPrefix(e.Error(), path+":") {
									failed = true
									t.Logf("known gap: %s (%v)", pw, e)
									continue
								}
								kept = append(kept, e)
							}
							errs = kept
							if !failed {
								t.Errorf("%s passes now: remove it from protocolPathGaps", path)
							}
						}
						switch {
						case len(errs) > 0 && known:
							t.Skipf("known gap: %s (%v)", why, errs)
						case len(errs) > 0:
							for _, e := range errs {
								t.Error(e)
							}
						case known:
							t.Errorf("passes now: remove %q from protocolReadGaps", v.Name)
						}
					})
				}
			}
		})
	}
}

func readPaths(got any, c cborvectors.Case) []error {
	var errs []error
	dv := toDriverValue(got)
	p := c.New()
	if sc, ok := p.(stdsql.Scanner); ok {
		if err := sc.Scan(dv); err != nil {
			errs = append(errs, errorfTest("sql-rows: Scan(%#v): %v", dv, err))
		} else if err := c.Check(p); err != nil {
			errs = append(errs, errorfTest("sql-rows: %v", err))
		}
	} else if tp, ok := p.(*time.Time); ok {
		if tv, ok := dv.(time.Time); !ok {
			errs = append(errs, errorfTest("sql-rows: driver value %T, want time.Time", dv))
		} else if *tp = tv; c.Check(tp) != nil {
			errs = append(errs, errorfTest("sql-rows: %v", c.Check(tp)))
		}
	}

	elem := reflect.TypeOf(c.New()).Elem()
	if isPluckElem(elem) {
		out, ok := pluckValue(elem, got)
		if !ok {
			errs = append(errs, errorfTest("pluck: pluckValue(%s, %#v) failed", elem, got))
		} else {
			q := reflect.New(elem)
			q.Elem().Set(out)
			if err := c.Check(q.Interface()); err != nil {
				errs = append(errs, errorfTest("pluck: %v", err))
			}
		}
	}
	return errs
}

type testError string

func (e testError) Error() string { return string(e) }

func errorfTest(format string, a ...any) error {
	return testError(fmt.Sprintf(format, a...))
}
