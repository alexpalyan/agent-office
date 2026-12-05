package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// OrderedPair is one key-value entry in an OrderedObject.
type OrderedPair struct {
	Key   string
	Value any
}

// OrderedObject preserves JSON object key order and raw json.Number literals.
type OrderedObject struct {
	Pairs []OrderedPair
}

// NewOrderedObject creates an empty OrderedObject.
func NewOrderedObject() *OrderedObject {
	return &OrderedObject{}
}

// Get returns the value for key and whether it was found.
func (o *OrderedObject) Get(key string) (any, bool) {
	if o == nil {
		return nil, false
	}
	for _, p := range o.Pairs {
		if p.Key == key {
			return p.Value, true
		}
	}
	return nil, false
}

// Set updates key in-place if present, or appends it at the end.
func (o *OrderedObject) Set(key string, val any) {
	for i := range o.Pairs {
		if o.Pairs[i].Key == key {
			o.Pairs[i].Value = val
			return
		}
	}
	o.Pairs = append(o.Pairs, OrderedPair{Key: key, Value: val})
}

// Delete removes key from o while preserving the order of all other keys.
func (o *OrderedObject) Delete(key string) {
	if o == nil {
		return
	}
	for i, p := range o.Pairs {
		if p.Key == key {
			o.Pairs = append(o.Pairs[:i], o.Pairs[i+1:]...)
			return
		}
	}
}

// Len returns the number of keys in o.
func (o *OrderedObject) Len() int {
	if o == nil {
		return 0
	}
	return len(o.Pairs)
}

// ParseOrderedObject parses a JSON object preserving key order and exact number literals.
func ParseOrderedObject(data []byte, path string) (*OrderedObject, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return NewOrderedObject(), nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	val, err := decodeValue(dec)
	if err != nil {
		return nil, fmt.Errorf("%s is not a valid JSON object; refusing to modify (%v)", path, err)
	}
	obj, ok := val.(*OrderedObject)
	if !ok || obj == nil {
		return nil, fmt.Errorf("%s is not a JSON object; refusing to modify", path)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("%s has trailing data after JSON object; refusing to modify", path)
	}
	return obj, nil
}

func decodeValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	switch delim {
	case '{':
		obj := NewOrderedObject()
		for dec.More() {
			kTok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, ok := kTok.(string)
			if !ok {
				return nil, errors.New("expected string key")
			}
			v, err := decodeValue(dec)
			if err != nil {
				return nil, err
			}
			obj.Set(key, v)
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim('}') {
			return nil, errors.New("expected '}'")
		}
		return obj, nil
	case '[':
		var arr []any
		for dec.More() {
			v, err := decodeValue(dec)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim(']') {
			return nil, errors.New("expected ']'")
		}
		if arr == nil {
			arr = []any{}
		}
		return arr, nil
	default:
		return nil, fmt.Errorf("unexpected delimiter %v", delim)
	}
}

// FormatOrdered serializes o with 2-space indentation, preserved key order, exact numbers, and trailing newline.
func FormatOrdered(o *OrderedObject) ([]byte, error) {
	var buf bytes.Buffer
	if err := writeOrderedValue(&buf, o, 0); err != nil {
		return nil, err
	}
	buf.WriteByte('\n')
	return buf.Bytes(), nil
}

func writeOrderedValue(buf *bytes.Buffer, v any, indent int) error {
	switch val := v.(type) {
	case *OrderedObject:
		if val == nil || len(val.Pairs) == 0 {
			buf.WriteString("{}")
			return nil
		}
		buf.WriteString("{\n")
		for i, p := range val.Pairs {
			buf.WriteString(strings.Repeat("  ", indent+1))
			if err := writeJSONString(buf, p.Key); err != nil {
				return err
			}
			buf.WriteString(": ")
			if err := writeOrderedValue(buf, p.Value, indent+1); err != nil {
				return err
			}
			if i+1 < len(val.Pairs) {
				buf.WriteByte(',')
			}
			buf.WriteByte('\n')
		}
		buf.WriteString(strings.Repeat("  ", indent))
		buf.WriteByte('}')
		return nil
	case []any:
		if len(val) == 0 {
			buf.WriteString("[]")
			return nil
		}
		buf.WriteString("[\n")
		for i, item := range val {
			buf.WriteString(strings.Repeat("  ", indent+1))
			if err := writeOrderedValue(buf, item, indent+1); err != nil {
				return err
			}
			if i+1 < len(val) {
				buf.WriteByte(',')
			}
			buf.WriteByte('\n')
		}
		buf.WriteString(strings.Repeat("  ", indent))
		buf.WriteByte(']')
		return nil
	case json.Number:
		buf.WriteString(val.String())
		return nil
	case string:
		return writeJSONString(buf, val)
	default:
		b, err := json.Marshal(val)
		if err != nil {
			return err
		}
		buf.Write(b)
		return nil
	}
}

func writeJSONString(buf *bytes.Buffer, s string) error {
	var tmp bytes.Buffer
	enc := json.NewEncoder(&tmp)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return err
	}
	buf.Write(bytes.TrimSuffix(tmp.Bytes(), []byte("\n")))
	return nil
}

func orderedObjFromMap(m map[string]any) *OrderedObject {
	// Helper for constructing new tool entries in deterministic order.
	return nil
}

func orderedEqual(a, b any) bool {
	var ba, bb bytes.Buffer
	if err := writeOrderedValue(&ba, a, 0); err != nil {
		return false
	}
	if err := writeOrderedValue(&bb, b, 0); err != nil {
		return false
	}
	return bytes.Equal(ba.Bytes(), bb.Bytes())
}
