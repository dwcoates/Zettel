package repeats

// values.go -- WHAT A RECORD'S VALUES SAY: the exact bytes two equal values
// share, the copy a count keeps of them, and the range of those that measure.

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"time"

	"zettel/logging/logsite"
)

func appendString(key []byte, s string) []byte {
	key = binary.AppendUvarint(key, uint64(len(s)))
	return append(key, s...)
}

func appendInt(key []byte, n int64) []byte { return binary.AppendVarint(key, n) }

// appendValue appends V's type and value. Two values append the same bytes
// only when a record shows them the same, in its context and in its message.
// The kinds a log call passes cost no allocation; any other is told by what
// a record shows of it.
func appendValue(key []byte, v any) []byte {
	switch t := v.(type) {
	case nil:
		return append(key, 'n')
	case string:
		return appendString(append(key, 's'), t)
	case bool:
		if t {
			return append(key, 't')
		}
		return append(key, 'f')
	case int:
		return appendInt(append(key, 'i'), int64(t))
	case int64:
		return appendInt(append(key, 'l'), t)
	case []string:
		// A nil slice reads null and an empty one [].
		if t == nil {
			return append(key, 'z')
		}
		key = binary.AppendUvarint(append(key, 'a'), uint64(len(t)))
		for _, s := range t {
			key = appendString(key, s)
		}
		return key
	case time.Time:
		return t.AppendFormat(append(key, 'd'), time.RFC3339Nano+" MST")
	}
	start := len(key)
	if key, ok := appendKind(append(key, 'k'), reflect.ValueOf(v)); ok {
		return key
	}
	return appendShown(append(key[:start], 'j'), v)
}

// appendKind appends a value of a plain kind, or a slice, array or struct of
// them, under its type's name. It answers false for one that holds anything
// else (a pointer, a map, a function), whose value is not all here.
func appendKind(key []byte, v reflect.Value) ([]byte, bool) {
	key = appendString(key, v.Type().String())
	switch v.Kind() {
	case reflect.String:
		return appendString(key, v.String()), true
	case reflect.Bool:
		if v.Bool() {
			return append(key, 't'), true
		}
		return append(key, 'f'), true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return appendInt(key, v.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return binary.AppendUvarint(key, v.Uint()), true
	case reflect.Float32, reflect.Float64:
		return binary.BigEndian.AppendUint64(key, math.Float64bits(v.Float())), true
	case reflect.Interface:
		if v.IsNil() {
			return append(key, 'z'), true
		}
		return appendKind(key, v.Elem())
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.IsNil() {
			return append(key, 'z'), true
		}
		key = binary.AppendUvarint(append(key, 'a'), uint64(v.Len()))
		for i := range v.Len() {
			var ok bool
			if key, ok = appendKind(key, v.Index(i)); !ok {
				return key, false
			}
		}
		return key, true
	case reflect.Struct:
		for i := range v.NumField() {
			var ok bool
			if key, ok = appendKind(key, v.Field(i)); !ok {
				return key, false
			}
		}
		return key, true
	}
	return key, false
}

// appendShown appends all a record can show of V: its JSON in the context,
// and its text in the message.
func appendShown(key []byte, v any) []byte {
	encoded, err := json.Marshal(v)
	if err != nil {
		// Whether a record may hold such a value is its writer's to say.
		encoded = nil
	}
	key = appendString(key, string(encoded))
	return appendString(key, spelled(v))
}

// spelled is logsite.Text(V) for a value its record's template need not name.
// The writer spells only the values the template names, so a method that
// panics (a nil pointer's String, the Error of one that wraps no cause) never
// stopped the record, and does not here: fmt spells such a value itself.
func spelled(v any) (text string) {
	defer func() {
		if recover() != nil {
			text = fmt.Sprint(v)
		}
	}()
	return logsite.Text(v)
}

// said is a record's context as a count keeps it. The caller's own maps and
// slices may change once its log call returns, so nothing of them is held.
type said struct {
	fields map[string]any
	// texts are the messages' spellings of the values whose kept copy would
	// be spelled otherwise.
	texts map[string]string
}

// keep copies FIELDS, but for those that measure.
func keep(fields map[string]any, measuring []string) said {
	out := said{fields: make(map[string]any, len(fields))}
	for name, v := range fields {
		if slices.Contains(measuring, name) {
			continue
		}
		plain, same := copyOf(v)
		out.fields[name] = plain
		if !same {
			if out.texts == nil {
				out.texts = map[string]string{}
			}
			out.texts[name] = spelled(v)
		}
	}
	return out
}

// copyOf answers a copy of V no caller shares, made of plain JSON values, and
// whether a message spells it as it does V.
func copyOf(v any) (plain any, same bool) {
	switch t := v.(type) {
	case nil, time.Time:
		return v, true
	case []string:
		return slices.Clone(t), true
	}
	switch value := reflect.ValueOf(v); value.Kind() {
	case reflect.Float32, reflect.Float64:
		if n := value.Float(); math.IsNaN(n) || math.IsInf(n, 0) {
			// No JSON holds it.
			return spelled(v), true
		}
		return v, true
	case reflect.String, reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return v, true
	}
	encoded, err := json.Marshal(v)
	if err != nil {
		return spelled(v), true
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	if err := decoder.Decode(&plain); err != nil {
		panic(fmt.Sprintf("repeats: a value's own JSON does not decode: %v", err))
	}
	return plainNumbers(plain), false
}

// plainNumbers replaces each json.Number in V with the number it spells.
func plainNumbers(v any) any {
	switch t := v.(type) {
	case json.Number:
		if n, err := t.Int64(); err == nil {
			return n
		}
		if n, err := strconv.ParseUint(t.String(), 10, 64); err == nil {
			return n
		}
		if n, err := t.Float64(); err == nil {
			return n
		}
		return t.String()
	case []any:
		for i := range t {
			t[i] = plainNumbers(t[i])
		}
	case map[string]any:
		for name := range t {
			t[name] = plainNumbers(t[name])
		}
	}
	return v
}

// measured is one value of a measuring field.
type measured struct {
	// value is an int64, or a float64 when it is no such integer.
	value any
	text  string
}

// span is the least and greatest value a measuring field took.
type span struct {
	name            string
	least, greatest measured
}

// text is how a message spells the range.
func (s span) text() string {
	if s.least.text == s.greatest.text {
		return s.least.text
	}
	return s.least.text + ".." + s.greatest.text
}

// widen adds one repeat's measuring fields to RANGES. A field its record does
// not hold measured nothing.
func widen(ranges []span, fields map[string]any, measuring []string) []span {
	for _, name := range measuring {
		v, ok := fields[name]
		if !ok {
			continue
		}
		n := numberOf(name, v)
		i := slices.IndexFunc(ranges, func(s span) bool { return s.name == name })
		if i < 0 {
			m := measured{value: n, text: logsite.Text(v)}
			ranges = append(ranges, span{name: name, least: m, greatest: m})
			continue
		}
		if less(n, ranges[i].least.value) {
			ranges[i].least = measured{value: n, text: logsite.Text(v)}
		}
		if less(ranges[i].greatest.value, n) {
			ranges[i].greatest = measured{value: n, text: logsite.Text(v)}
		}
	}
	return ranges
}

// numberOf answers the number V is. A measuring field that holds none is a
// defect of the call that declared it: it has no least and no greatest. A
// uint64 above the greatest int64 is answered as the float64 nearest it, which
// is near enough for a range: the count's message still says it as it was given.
func numberOf(name string, v any) any {
	switch n := reflect.ValueOf(v); n.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return n.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if n.Uint() <= math.MaxInt64 {
			return int64(n.Uint())
		}
		return float64(n.Uint())
	case reflect.Float32, reflect.Float64:
		return n.Float()
	}
	panic(notANumber(name, v))
}

// RequireNumbers panics when a field of FIELDS that MEASURING names holds no
// number, as Admit does: for a test's logger, which counts nothing.
func RequireNumbers(fields map[string]any, measuring []string) {
	for _, name := range measuring {
		if v, ok := fields[name]; ok {
			requireNumber(name, v)
		}
	}
}

// requireNumber panics when V, the measuring field NAME's value, is none.
func requireNumber(name string, v any) {
	switch v.(type) {
	case int, int64, float64, time.Duration:
		return
	}
	numberOf(name, v)
}

func notANumber(name string, v any) string {
	return fmt.Sprintf("repeats: the field %q is declared as measuring only, and %v (%T) is no number", name, v, v)
}

func less(a, b any) bool {
	x, xInt := a.(int64)
	y, yInt := b.(int64)
	if xInt && yInt {
		return x < y
	}
	return asFloat(a) < asFloat(b)
}

func asFloat(v any) float64 {
	if n, ok := v.(int64); ok {
		return float64(n)
	}
	return v.(float64)
}
