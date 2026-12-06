package legacy

import (
	"fmt"
	"sort"
	"testing"
	"unicode/utf8"

	"wscs2/internal/protocol"
)

// Keep the previous field-by-field validator as an independent oracle for the
// compiled fast path, including duplicate singular and unknown-field behavior.
func referenceValidate(s schema, name string, msg protocol.Message, depth int) error {
	if depth > 16 || s[name] == nil {
		return protocol.ErrMalformed
	}
	for _, field := range s[name].fields {
		if field.Required && !msg.Has(field.Number) {
			return protocol.ErrMalformed
		}
		for _, value := range msg {
			if value.Number != field.Number {
				continue
			}
			if value.Type != wireType(field.Type) || field.Type == "string" && !utf8.Valid(value.Data) {
				return protocol.ErrMalformed
			}
			if field.Type == "message" {
				nested, err := protocol.Decode(value.Data)
				if err != nil {
					return err
				}
				if field.Message != "" {
					if err := referenceValidate(s, field.Message, nested, depth+1); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func validSchemaMessage(t testing.TB, s schema, name string, depth int) protocol.Message {
	t.Helper()
	if depth > 16 || s[name] == nil {
		t.Fatalf("invalid fixture schema %s at depth %d", name, depth)
	}
	var msg protocol.Message
	fields := make([]fieldSpec, 0, len(s[name].fields))
	for _, field := range s[name].fields {
		fields = append(fields, field)
	}
	sort.Slice(fields, func(i, j int) bool { return fields[i].Number < fields[j].Number })
	for _, field := range fields {
		value := protocol.Field{Number: field.Number, Type: wireType(field.Type)}
		if field.Type == "message" && field.Message != "" {
			value.Data = validSchemaMessage(t, s, field.Message, depth+1).Marshal()
		}
		msg = append(msg, value)
	}
	return msg
}

func TestCompiledSchemaMatchesReferenceForEveryRecoveredMessage(t *testing.T) {
	s, _, err := loadSchema()
	if err != nil {
		t.Fatal(err)
	}
	if len(s) != 258 {
		t.Fatal("protocol evidence count changed")
	}
	for name, spec := range s {
		t.Run(name, func(t *testing.T) {
			check := func(msg protocol.Message, valid bool) {
				t.Helper()
				compiledOK := s.validate(name, msg, 0) == nil
				referenceOK := referenceValidate(s, name, msg, 0) == nil
				if compiledOK != valid || compiledOK != referenceOK {
					t.Fatalf("validation mismatch: compiled=%v reference=%v want=%v", compiledOK, referenceOK, valid)
				}
			}
			msg := validSchemaMessage(t, s, name, 0)
			check(msg, true)
			unknown := append(append(protocol.Message(nil), msg...), protocol.Field{Number: (1 << 29) - 1, Type: 2, Data: []byte{0xff}})
			check(unknown, true)
			for _, field := range spec.fields {
				// Singular duplicates and repeated fields must not satisfy a
				// different required field, or hide a wrong earlier wire type.
				duplicate := append(append(protocol.Message(nil), msg...), protocol.Field{Number: field.Number, Type: wireType(field.Type)})
				for _, original := range msg {
					if original.Number == field.Number {
						duplicate[len(duplicate)-1] = original
					}
				}
				check(duplicate, true)
				bad := append(protocol.Message(nil), duplicate...)
				bad[len(bad)-1].Type = 2
				if wireType(field.Type) == 2 {
					bad[len(bad)-1].Type = 0
				}
				check(bad, false)
				if field.Required {
					missing := make(protocol.Message, 0, len(msg))
					for _, value := range msg {
						if value.Number != field.Number {
							missing = append(missing, value)
						}
					}
					check(missing, false)
				}
				if field.Type == "string" || field.Type == "message" {
					bad = append(protocol.Message(nil), duplicate...)
					bad[len(bad)-1].Data = []byte{0xff}
					check(bad, false)
				}
			}
		})
	}
}

func TestCompiledRequiredMaskHandlesDuplicatesAndMoreThan64Fields(t *testing.T) {
	fields := make(messageFields)
	var msg protocol.Message
	for number := uint32(1); number <= 70; number++ {
		fields[fmt.Sprint(number)] = fieldSpec{Number: number, Type: "int32", Required: true}
		msg.AddUint(number, 0)
	}
	s, err := compileSchema(map[string]messageFields{"wide": fields})
	if err != nil || s.validate("wide", msg, 0) != nil {
		t.Fatalf("wide required schema rejected: %v", err)
	}
	// Replace a required field beyond the mask with a duplicate of field 1.
	msg[69].Number = 1
	if s.validate("wide", msg, 0) == nil {
		t.Fatal("duplicate scalar hid missing required field beyond the mask")
	}
	msg[69].Number, msg[1].Number = 70, 1
	if s.validate("wide", msg, 0) == nil {
		t.Fatal("duplicate scalar hid missing required field inside the mask")
	}
}

func TestCompiledSchemaRetainsNestedDepthLimit(t *testing.T) {
	s, err := compileSchema(map[string]messageFields{"node": {
		"child": {Number: 1, Type: "message", Message: "node"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	var msg protocol.Message
	for range 16 {
		msg = protocol.Message{{Number: 1, Type: 2, Data: msg.Marshal()}}
	}
	if s.validate("node", msg, 0) != nil {
		t.Fatal("valid nesting was rejected")
	}
	msg = protocol.Message{{Number: 1, Type: 2, Data: msg.Marshal()}}
	if s.validate("node", msg, 0) == nil {
		t.Fatal("nesting limit was removed")
	}
}

func FuzzCompiledSchemaValidation(f *testing.F) {
	s, _, err := loadSchema()
	if err != nil {
		f.Fatal(err)
	}
	names := make([]string, 0, len(s))
	for name := range s {
		names = append(names, name)
	}
	sort.Strings(names)
	for index, name := range names {
		f.Add(uint16(index), validSchemaMessage(f, s, name, 0).Marshal())
	}
	f.Fuzz(func(t *testing.T, index uint16, data []byte) {
		msg, err := protocol.Decode(data)
		if err != nil {
			return
		}
		name := names[int(index)%len(names)]
		if (s.validate(name, msg, 0) == nil) != (referenceValidate(s, name, msg, 0) == nil) {
			t.Fatal("compiled validation differs from reference after buffer reuse")
		}
	})
}
