package cborvectors

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/big"
	"strings"
	"unicode/utf8"
)

// ValidateWire checks that data is one CBOR item SurrealDB 4.0's strict
// decoder accepts, following spec/cbor-tags.yaml: only the tags in the table
// (refusing the text forms 0, 9 and 13, and under plain cbor the cbor.2 tags
// 100 and 180 to 193), integers within i64, unique text map keys, NONE only
// around null, well-formed datetimes, durations, uuids, decimals, record ids,
// ranges, files and geometries. It also refuses what the server accepts but
// never sends (indefinite lengths, string-form record ids), since the driver
// must not produce those either.
//
// It is how the tests check that the driver never produces a `reject`
// vector's encoding; it is itself checked against every vector.
func ValidateWire(data []byte, format string) error {
	w := &wire{data: data, cbor2: format == "cbor.2"}
	if _, err := w.item(); err != nil {
		return err
	}
	if w.pos != len(data) {
		return fmt.Errorf("%d trailing bytes", len(data)-w.pos)
	}
	return nil
}

type wire struct {
	data  []byte
	pos   int
	cbor2 bool
	// bigNext lets the next item be an unsigned integer past i64 (a u64:
	// tag 186 content, or duration seconds); bigFirst does so for the
	// first item of the next array (tag 14).
	bigNext, bigFirst bool
}

// node is what ValidateWire remembers of a decoded item, for the checks a
// tag makes on its content.
type node struct {
	major byte
	tag   uint64 // when major == 6
	neg   bool
	uint  uint64 // value of major 0/1 (1: -1-uint)
	text  string
	bytes int
	items []node // array items, or tag content as items[0]
	float bool
	null  bool
	keys  int // map entries
}

const (
	chronoMinSeconds = -8334601228800 // -262143-01-01T00:00:00Z
	chronoMaxSeconds = 8210266876799  // +262142-12-31T23:59:59Z
)

func (w *wire) head() (major, info byte, arg uint64, err error) {
	if w.pos >= len(w.data) {
		return 0, 0, 0, fmt.Errorf("unexpected end of data")
	}
	b := w.data[w.pos]
	w.pos++
	major, info = b>>5, b&0x1f
	switch {
	case info < 24:
		return major, info, uint64(info), nil
	case info <= 27:
		n := 1 << (info - 24)
		if w.pos+n > len(w.data) {
			return 0, 0, 0, fmt.Errorf("truncated argument")
		}
		buf := make([]byte, 8)
		copy(buf[8-n:], w.data[w.pos:w.pos+n])
		w.pos += n
		return major, info, binary.BigEndian.Uint64(buf), nil
	case info == 31:
		return major, info, 0, fmt.Errorf("indefinite length (major type %d)", major)
	}
	return major, info, 0, fmt.Errorf("reserved additional information %d", info)
}

//nolint:gocyclo // one case per major type
func (w *wire) item() (node, error) {
	major, info, arg, err := w.head()
	if err != nil {
		return node{}, err
	}
	switch major {
	case 0, 1:
		allowed := w.bigNext && major == 0
		w.bigNext = false
		if arg > math.MaxInt64 && !allowed {
			return node{}, fmt.Errorf("integer outside i64 (major %d, %d)", major, arg)
		}
		return node{major: major, neg: major == 1, uint: arg}, nil
	case 2, 3:
		if uint64(len(w.data)-w.pos) < arg {
			return node{}, fmt.Errorf("truncated string")
		}
		s := w.data[w.pos : w.pos+int(arg)]
		w.pos += int(arg)
		if major == 2 {
			return node{major: 2, bytes: len(s)}, nil
		}
		if !utf8.Valid(s) {
			return node{}, fmt.Errorf("text is not valid UTF-8")
		}
		return node{major: 3, text: string(s)}, nil
	case 4:
		n := node{major: 4}
		firstBig := w.bigFirst
		w.bigFirst, w.bigNext = false, false
		for i := uint64(0); i < arg; i++ {
			w.bigNext = i == 0 && firstBig
			it, err := w.item()
			if err != nil {
				return node{}, err
			}
			n.items = append(n.items, it)
		}
		return n, nil
	case 5:
		seen := map[string]bool{}
		for i := uint64(0); i < arg; i++ {
			k, err := w.item()
			if err != nil {
				return node{}, err
			}
			if k.major != 3 {
				return node{}, fmt.Errorf("map key is not text")
			}
			if seen[k.text] {
				return node{}, fmt.Errorf("duplicate map key %q", k.text)
			}
			seen[k.text] = true
			if _, err := w.item(); err != nil {
				return node{}, err
			}
		}
		return node{major: 5, keys: int(arg)}, nil
	case 6:
		w.bigNext = arg == 186 && w.cbor2
		w.bigFirst = arg == 14
		content, err := w.item()
		w.bigNext, w.bigFirst = false, false
		if err != nil {
			return node{}, err
		}
		n := node{major: 6, tag: arg, items: []node{content}}
		return n, w.checkTag(arg, content)
	case 7:
		switch {
		case info == 20 || info == 21:
			return node{major: 7}, nil
		case info == 22:
			return node{major: 7, null: true}, nil
		case info >= 25 && info <= 27:
			return node{major: 7, float: true}, nil
		}
		return node{}, fmt.Errorf("simple value %d is not a SurrealDB value", info)
	}
	return node{}, fmt.Errorf("bad major type %d", major)
}

func isInt(n node) bool { return n.major == 0 || n.major == 1 }

func isUint(n node) bool { return n.major == 0 }

func tagged(n node, tags ...uint64) bool {
	if n.major != 6 {
		return false
	}
	for _, t := range tags {
		if n.tag == t {
			return true
		}
	}
	return false
}

//nolint:gocyclo // one case per tag
func (w *wire) checkTag(tag uint64, c node) error {
	switch tag {
	case 6: // NONE
		if !c.null {
			return fmt.Errorf("tag 6 (NONE) around something other than null")
		}
	case 7: // table
		if c.major != 3 {
			return fmt.Errorf("tag 7 (table) content is not text")
		}
	case 8: // record id
		if c.major != 4 || len(c.items) != 2 {
			return fmt.Errorf("tag 8 (record id) is not a [table, key] array (string-form ids are not sent)")
		}
		if c.items[0].major != 3 {
			return fmt.Errorf("tag 8 table is not text")
		}
		if err := recordKey(c.items[1], true); err != nil {
			return fmt.Errorf("tag 8 key: %w", err)
		}
	case 10: // decimal
		if c.major != 3 {
			return fmt.Errorf("tag 10 (decimal) content is not text")
		}
		return checkDecimal(c.text)
	case 12: // datetime
		if c.major != 4 || len(c.items) != 2 || !isInt(c.items[0]) || !isUint(c.items[1]) {
			return fmt.Errorf("tag 12 (datetime) is not [seconds, unsigned nanoseconds]")
		}
		if c.items[1].uint > 999999999 {
			return fmt.Errorf("tag 12 nanoseconds %d out of range", c.items[1].uint)
		}
		s := int64(c.items[0].uint)
		if c.items[0].neg {
			s = -1 - s
		}
		if s < chronoMinSeconds || s > chronoMaxSeconds {
			return fmt.Errorf("tag 12 seconds %d outside the datetimes SurrealDB holds", s)
		}
	case 14: // duration
		if c.major != 4 || len(c.items) > 2 {
			return fmt.Errorf("tag 14 (duration) is not [], [seconds] or [seconds, nanoseconds]")
		}
		for _, it := range c.items {
			if !isUint(it) {
				return fmt.Errorf("tag 14 (duration) holds a negative or non-integer part")
			}
		}
		if len(c.items) == 2 && c.items[1].uint > 999999999 {
			return fmt.Errorf("tag 14 nanoseconds %d out of range", c.items[1].uint)
		}
	case 37: // uuid
		if c.major != 2 || c.bytes != 16 {
			return fmt.Errorf("tag 37 (uuid) is not 16 bytes")
		}
	case 49: // range
		return checkRange(c, false)
	case 50, 51: // bounds, only inside a range
	case 55: // file
		if c.major != 4 || len(c.items) != 2 || c.items[0].major != 3 || c.items[1].major != 3 {
			return fmt.Errorf("tag 55 (file) is not [bucket, key] text")
		}
	case 56: // set
		if c.major != 4 {
			return fmt.Errorf("tag 56 (set) is not an array")
		}
	case 88: // point
		if c.major != 4 || len(c.items) != 2 {
			return fmt.Errorf("tag 88 (point) is not [x, y]")
		}
		for _, it := range c.items {
			if !it.float && !isInt(it) {
				return fmt.Errorf("tag 88 coordinate is not a number")
			}
		}
	case 89, 91: // line, multipoint
		return geometryItems(tag, c, 88)
	case 90: // polygon
		if c.major == 4 && len(c.items) == 0 {
			return fmt.Errorf("tag 90 (polygon) has no rings")
		}
		return geometryItems(tag, c, 89)
	case 92: // multiline
		return geometryItems(tag, c, 89)
	case 93: // multipolygon
		return geometryItems(tag, c, 90)
	case 94: // collection
		return geometryItems(tag, c, 88, 89, 90, 91, 92, 93, 94)
	case 100, 180, 181, 182, 183, 184, 185, 186, 187, 188, 189, 190, 191, 192, 193:
		if !w.cbor2 {
			return fmt.Errorf("tag %d is cbor.2 only", tag)
		}
	default:
		return fmt.Errorf("tag %d is refused or unknown", tag)
	}
	return nil
}

func geometryItems(tag uint64, c node, want ...uint64) error {
	if c.major != 4 {
		return fmt.Errorf("tag %d content is not an array", tag)
	}
	for _, it := range c.items {
		if !tagged(it, want...) {
			return fmt.Errorf("tag %d holds something other than tags %v", tag, want)
		}
	}
	return nil
}

// recordKey checks a record id key: text, i64, array, object, uuid or (at the
// top level) a range of keys.
func recordKey(k node, top bool) error {
	switch {
	case k.major == 3, isInt(k), k.major == 4, k.major == 5, tagged(k, 37):
		return nil
	case top && tagged(k, 49):
		return checkRange(k.items[0], true)
	}
	return fmt.Errorf("major type %d (tag %d) is not a record id key", k.major, k.tag)
}

func checkRange(c node, keys bool) error {
	if c.major != 4 || len(c.items) != 2 {
		return fmt.Errorf("tag 49 (range) is not [start, end]")
	}
	for _, b := range c.items {
		if b.null {
			continue
		}
		if !tagged(b, 50, 51) {
			return fmt.Errorf("range bound is not null or tag 50/51")
		}
		if keys {
			if err := recordKey(b.items[0], false); err != nil {
				return fmt.Errorf("range bound: %w", err)
			}
		}
	}
	return nil
}

// checkDecimal accepts the text rust_decimal parses exactly: an optional
// minus, digits and an optional fraction, with a mantissa below 2^96 and at
// most 28 fractional digits.
func checkDecimal(s string) error {
	t := strings.TrimPrefix(s, "-")
	intPart, frac, _ := strings.Cut(t, ".")
	if intPart == "" || strings.Trim(intPart, "0123456789") != "" || strings.Trim(frac, "0123456789") != "" ||
		(strings.Contains(t, ".") && frac == "") {
		return fmt.Errorf("decimal %q is not plain decimal text", s)
	}
	if len(frac) > 28 {
		return fmt.Errorf("decimal %q has more than 28 fractional digits", s)
	}
	m, _ := new(big.Int).SetString(intPart+frac, 10)
	if m.Cmp(new(big.Int).Lsh(big.NewInt(1), 96)) >= 0 {
		return fmt.Errorf("decimal %q does not fit a 96-bit mantissa", s)
	}
	return nil
}
