// Package cborvectors loads SurrealDB's cross-SDK CBOR conformance vectors
// (github.com/surrealdb/surrealdb-protocol, spec/vectors) and maps them onto
// the driver's types, for the conformance tests in ./types and the root
// package. It is test support only; nothing outside tests imports it.
//
// The vectors are vendored, unmodified, under testdata/surrealdb-protocol from
// surrealdb-protocol v0.15.0 (commit d6aba866653c4d271a10fe0df49aaabe3b82bd75),
// the release surrealdb.go v2.0.1 pins. They are Apache-2.0; the license is
// next to them. The protocol's spec/README.md asks SDKs to vendor the files
// rather than fetch them at test time, so the tests run offline and in every
// `go test`. To check a newer release, point SURREALDB_PROTOCOL_DIR at a
// checkout of the protocol repository; to bump the vendored copy, copy its
// spec/vectors/cbor.yaml and cbor2.yaml (and LICENSE) over these and update
// the version above. When neither is available the tests skip.
package cborvectors

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"gopkg.in/yaml.v3"
)

// EnvProtocolDir names a checkout of github.com/surrealdb/surrealdb-protocol
// to read the vectors from instead of the vendored copy (same variable as the
// official Go SDK's tests).
const EnvProtocolDir = "SURREALDB_PROTOCOL_DIR"

// ProtocolVersion is the surrealdb-protocol release the vendored vectors come from.
const ProtocolVersion = "v0.15.0"

// Vector is one entry of a vector file.
type Vector struct {
	Name      string   `yaml:"name"`
	Kind      string   `yaml:"kind"` // canonical, decode or reject
	Formats   []string `yaml:"formats"`
	Since     string   `yaml:"since"`
	Surql     string   `yaml:"surql"`
	Value     any      `yaml:"value"`
	CBOR      string   `yaml:"cbor"`
	Canonical string   `yaml:"canonical"`
	Raw       bool     `yaml:"raw"`
	Diag      string   `yaml:"diag"`
	// File is the vector file it came from (cbor.yaml or cbor2.yaml).
	File string `yaml:"-"`
}

type vectorFile struct {
	Version int      `yaml:"version"`
	Vectors []Vector `yaml:"vectors"`
}

// HoldsFor reports whether the vector applies to the CBOR dialect format
// ("cbor" or "cbor.2").
func (v *Vector) HoldsFor(format string) bool {
	if len(v.Formats) == 0 {
		return true
	}
	for _, f := range v.Formats {
		if f == format {
			return true
		}
	}
	return false
}

// Bytes returns the vector's CBOR input.
func (v *Vector) Bytes(t testing.TB) []byte {
	t.Helper()
	return mustHex(t, v.CBOR)
}

// ServerBytes returns what the server sends for the vector's value: the
// `cbor` of a canonical vector, the `canonical` of a decode vector.
func (v *Vector) ServerBytes(t testing.TB) []byte {
	t.Helper()
	if v.Kind == "decode" {
		return mustHex(t, v.Canonical)
	}
	return mustHex(t, v.CBOR)
}

func mustHex(t testing.TB, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("bad hex %q: %v", s, err)
	}
	return b
}

// Dir returns the directory holding spec/vectors: $SURREALDB_PROTOCOL_DIR
// when set, else the vendored copy.
func Dir() string {
	if dir := os.Getenv(EnvProtocolDir); dir != "" {
		return dir
	}
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return ""
	}
	return filepath.Join(filepath.Dir(file), "testdata", "surrealdb-protocol")
}

// Load reads spec/vectors/<file> (cbor.yaml or cbor2.yaml). It skips the test
// when the vectors are not available.
func Load(t testing.TB, file string) []Vector {
	t.Helper()
	dir := Dir()
	path := filepath.Join(dir, "spec", "vectors", file)
	data, err := os.ReadFile(path) //nolint:gosec // test data path
	if err != nil {
		if os.Getenv(EnvProtocolDir) != "" {
			t.Fatalf("%s is set but %s cannot be read: %v", EnvProtocolDir, path, err)
		}
		t.Skipf("CBOR conformance vectors not available (%v); set %s to a surrealdb-protocol checkout", err, EnvProtocolDir)
	}
	var vf vectorFile
	if err := yaml.Unmarshal(data, &vf); err != nil {
		t.Fatalf("parsing %s: %v", path, err)
	}
	if vf.Version != 1 || len(vf.Vectors) == 0 {
		t.Fatalf("%s: unsupported vector file (version %d, %d vectors)", path, vf.Version, len(vf.Vectors))
	}
	for i := range vf.Vectors {
		vf.Vectors[i].File = file
	}
	return vf.Vectors
}
