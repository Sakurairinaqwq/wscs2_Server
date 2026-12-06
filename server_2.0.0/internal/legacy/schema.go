// Package legacy adapts the APK's recovered HTTP protobuf messages to game.
// Recovered field numbers and routes are embedded data, not hand-assigned IDs.
package legacy

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"unicode/utf8"

	"wscs2/internal/protocol"
)

//go:embed schema.json
var schemaJSON []byte

//go:embed routes.json
var routesJSON []byte

type fieldSpec struct {
	Number   uint32 `json:"number"`
	Type     string `json:"type"`
	Repeated bool   `json:"repeated"`
	Required bool   `json:"required"`
	Message  string `json:"message"`
}

type messageFields map[string]fieldSpec

type validationField struct {
	name        string
	spec        fieldSpec
	requiredBit uint64
}

// Field numbers and required bits are compiled once from the embedded APK
// evidence. Serving reads these maps without locks or per-request indexes.
type messageSpec struct {
	fields       messageFields
	byNumber     map[uint32]validationField
	required     []validationField
	requiredMask uint64
}

type schema map[string]*messageSpec

type routeSpec struct {
	Message string `json:"message"`
	ID      uint32 `json:"id"`
}

type routeTable struct {
	Requests  map[string]routeSpec `json:"requests"`
	Responses map[string]uint32    `json:"responses"`
}

func loadSchema() (schema, routeTable, error) {
	var fields map[string]messageFields
	var r routeTable
	if err := json.Unmarshal(schemaJSON, &fields); err != nil {
		return nil, r, err
	}
	if err := json.Unmarshal(routesJSON, &r); err != nil {
		return nil, r, err
	}
	if len(fields) == 0 || len(r.Requests) == 0 || r.Responses["s2c_error_code"] != 1000 {
		return nil, r, errors.New("legacy: invalid embedded protocol evidence")
	}
	s, err := compileSchema(fields)
	if err != nil {
		return nil, r, err
	}
	return s, r, nil
}

func compileSchema(messages map[string]messageFields) (schema, error) {
	s := make(schema, len(messages))
	for name, fields := range messages {
		spec := &messageSpec{fields: fields, byNumber: make(map[uint32]validationField, len(fields))}
		for fieldName, field := range fields {
			if field.Number == 0 || field.Number > (1<<29)-1 {
				return nil, fmt.Errorf("legacy: invalid field number for %s.%s", name, fieldName)
			}
			if _, duplicate := spec.byNumber[field.Number]; duplicate {
				return nil, fmt.Errorf("legacy: duplicate field number in %s", name)
			}
			compiled := validationField{name: fieldName, spec: field}
			if field.Required {
				// Current messages fit one mask. Larger future schemas retain
				// exact required checks through the fallback in validate.
				if len(spec.required) < 64 {
					compiled.requiredBit = uint64(1) << len(spec.required)
					spec.requiredMask |= compiled.requiredBit
				}
				spec.required = append(spec.required, compiled)
			}
			spec.byNumber[field.Number] = compiled
		}
		s[name] = spec
	}
	return s, nil
}

func wireType(typ string) byte {
	switch typ {
	case "double", "fixed64", "sfixed64":
		return 1
	case "string", "bytes", "message":
		return 2
	case "float", "fixed32", "sfixed32":
		return 5
	default:
		return 0
	}
}

// validate enforces the recovered proto2 required flags, nested message types,
// and wire types. It accepts unknown fields as the original protobuf runtime did.
func (s schema) validate(name string, msg protocol.Message, depth int) error {
	if depth > 16 {
		return protocol.ErrMalformed
	}
	spec, ok := s[name]
	if !ok {
		return fmt.Errorf("legacy: unknown schema %s", name)
	}
	var seen uint64
	for _, value := range msg {
		compiled, known := spec.byNumber[value.Number]
		if !known {
			continue
		}
		field := compiled.spec
		seen |= compiled.requiredBit
		if value.Type != wireType(field.Type) {
			return protocol.ErrMalformed
		}
		if field.Type == "string" && !utf8.Valid(value.Data) {
			return protocol.ErrMalformed
		}
		if field.Type == "message" {
			if err := s.validateNested(field.Message, value.Data, depth+1); err != nil {
				return err
			}
		}
	}
	if seen != spec.requiredMask || len(spec.required) > 64 {
		for _, field := range spec.required {
			if !msg.Has(field.spec.Number) {
				return fmt.Errorf("%w: missing %s.%s", protocol.ErrMalformed, name, field.name)
			}
		}
	}
	return nil
}

func (s schema) number(message, field string) uint32 {
	if spec := s[message]; spec != nil {
		return spec.fields[field].Number
	}
	return 0
}

type builder struct {
	schema schema
	name   string
	msg    protocol.Message
	err    error
}

func (s schema) build(name string) *builder { return &builder{schema: s, name: name} }

func (b *builder) field(name string, typ byte) (fieldSpec, bool) {
	spec := b.schema[b.name]
	if spec == nil {
		b.err = fmt.Errorf("legacy: unknown schema %s", b.name)
		return fieldSpec{}, false
	}
	f, ok := spec.fields[name]
	if !ok || wireType(f.Type) != typ {
		b.err = fmt.Errorf("legacy: unexpected %s.%s", b.name, name)
		return f, false
	}
	return f, b.err == nil
}

func (b *builder) u(name string, value uint64) *builder {
	if f, ok := b.field(name, 0); ok {
		if (f.Type == "int32" && value > math.MaxInt32) || (f.Type == "uint32" && value > math.MaxUint32) {
			b.err = fmt.Errorf("legacy: %s.%s exceeds wire range", b.name, name)
		} else {
			b.msg.AddUint(f.Number, value)
		}
	}
	return b
}

func (b *builder) str(name, value string) *builder {
	if f, ok := b.field(name, 2); ok && f.Type == "string" {
		b.msg.AddString(f.Number, value)
	} else if b.err == nil {
		b.err = fmt.Errorf("legacy: %s.%s is not a string", b.name, name)
	}
	return b
}

func (b *builder) nested(name string, child *builder) *builder {
	if f, ok := b.field(name, 2); ok && f.Type == "message" {
		if child.err != nil {
			b.err = child.err
		} else if f.Message != "" && child.name != f.Message {
			b.err = fmt.Errorf("legacy: wrong nested type %s", child.name)
		} else {
			b.msg.AddMessage(f.Number, child.msg)
		}
	}
	return b
}

func (b *builder) result() (protocol.Message, error) {
	if b.err != nil {
		return nil, b.err
	}
	if err := b.schema.validate(b.name, b.msg, 0); err != nil {
		return nil, err
	}
	return b.msg, nil
}
