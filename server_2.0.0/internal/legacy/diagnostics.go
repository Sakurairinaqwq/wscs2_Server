package legacy

import (
	"bytes"
	"encoding/binary"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"unicode/utf8"

	"wscs2/internal/protocol"
)

type wireOutline struct {
	Number uint32 `json:"number"`
	Wire   byte   `json:"wire"`
	Length int    `json:"length,omitempty"`
}

type wireShape struct {
	Length        int           `json:"length"`
	Fields        []wireOutline `json:"fields"`
	FieldCount    int           `json:"field_count"`
	Truncated     bool          `json:"outline_truncated,omitempty"`
	Failure       string        `json:"failure,omitempty"`
	FailureOffset int           `json:"failure_offset,omitempty"`
}

type fieldIssue struct {
	Field        string `json:"field"`
	Problem      string `json:"problem"`
	Number       uint32 `json:"number"`
	ExpectedWire byte   `json:"expected_wire,omitempty"`
	ActualWire   byte   `json:"actual_wire,omitempty"`
}

// diagnose is deliberately separate from validation. It observes only wire
// structure and trusted schema names, and cannot make a malformed request valid.
func (h *handler) diagnose(r *http.Request, route, message, stage string, body, head []byte) {
	if !h.diagnostics {
		return
	}
	// Diagnostics must not turn a handled protocol rejection into a new panic,
	// including when a user-supplied slog handler has failed.
	defer func() { _ = recover() }()
	attributes := []slog.Attr{
		slog.String("route", "/"+route), slog.String("schema", message), slog.String("stage", stage),
		slog.String("content_type", diagnosticContentType(r.Header.Get("Content-Type"))),
		slog.String("content_encoding", diagnosticContentEncoding(r.Header.Get("Content-Encoding"))),
		slog.String("body_shape_hint", structuralHint(body)), slog.Any("body_shape", inspectWire(body)),
	}
	if msg, err := protocol.Decode(body); err == nil {
		attributes = append(attributes, slog.Any("body_issues", h.schema.issues(message, msg, 0)))
	}
	if stage == "head_decode" || stage == "head_schema" || stage == "body_schema" || stage == "flow_range" {
		attributes = append(attributes, slog.Any("head_shape", inspectWire(head)))
		if msg, err := protocol.Decode(head); err == nil {
			attributes = append(attributes, slog.Any("head_issues", h.schema.issues("Head", msg, 0)))
		}
	}
	// An ID is recorded only if a complete 8-byte big-endian envelope matches
	// the known route's request ID, never by interpreting arbitrary payload bytes.
	if len(body) >= 8 && int(binary.BigEndian.Uint32(body[:4])) == len(body)-8 && binary.BigEndian.Uint32(body[4:8]) == h.routes.Requests[route].ID {
		attributes = append(attributes, slog.Bool("matching_be_envelope", true),
			slog.Any("envelope_payload_shape", inspectWire(body[8:])))
	}
	slog.Default().LogAttrs(r.Context(), slog.LevelWarn, "legacy_protocol_rejected", attributes...)
}

// diagnoseTable receives a table already resolved by the configured provider,
// never the raw request name or either MD5. It identifies a native loader stop
// without exposing any player/session data or response content.
func (h *handler) diagnoseTable(req request, table Table, matched bool) {
	if !h.diagnostics {
		return
	}
	defer func() { _ = recover() }()
	payloadBytes, activityBytes := len(table.Data), len(table.ActivityInfo)
	if matched {
		payloadBytes, activityBytes = 0, 0
	}
	slog.Info("legacy_table_response", "table_name", table.Name, "md5_matched", matched,
		"payload_bytes", payloadBytes, "activity_bytes", activityBytes, "flow", req.flow)
}

// inspectWire never records varint/fixed scalar values or length-delimited data.
// Up to 16 field tags are summarized; scanning is bounded by protocol.MaxFields.
func inspectWire(data []byte) wireShape {
	shape := wireShape{Length: len(data), Fields: make([]wireOutline, 0, 16)}
	inputLength := len(data)
	fail := func(reason string) wireShape {
		shape.Failure, shape.FailureOffset = reason, inputLength-len(data)
		return shape
	}
	for len(data) != 0 {
		if shape.FieldCount >= protocol.MaxFields {
			return fail("too_many_fields")
		}
		tag, size := binary.Uvarint(data)
		if size <= 0 {
			return fail("invalid_tag_varint")
		}
		if tag>>3 == 0 || tag>>3 > (1<<29)-1 {
			return fail("invalid_field_number")
		}
		data = data[size:]
		field := wireOutline{Number: uint32(tag >> 3), Wire: byte(tag & 7)}
		switch field.Wire {
		case 0:
			_, size = binary.Uvarint(data)
			if size <= 0 {
				return fail("invalid_scalar_varint")
			}
			data = data[size:]
		case 1:
			if len(data) < 8 {
				return fail("truncated_fixed64")
			}
			data = data[8:]
		case 2:
			length, size := binary.Uvarint(data)
			if size <= 0 {
				return fail("invalid_length_varint")
			}
			if length > uint64(len(data)-size) {
				return fail("truncated_bytes")
			}
			field.Length = int(length)
			data = data[size+int(length):]
		case 5:
			if len(data) < 4 {
				return fail("truncated_fixed32")
			}
			data = data[4:]
		default:
			shape.Fields = appendOutline(shape.Fields, field)
			return fail("unsupported_wire_type")
		}
		shape.FieldCount++
		shape.Fields = appendOutline(shape.Fields, field)
		shape.Truncated = shape.FieldCount > 16
	}
	return shape
}

func appendOutline(fields []wireOutline, field wireOutline) []wireOutline {
	if len(fields) < 16 {
		return append(fields, field)
	}
	return fields
}

// issues logs fixed schema field names only. No error string or field value is
// included, even for a malformed UTF-8 credential or name.
func (s schema) issues(name string, msg protocol.Message, depth int) []fieldIssue {
	var out []fieldIssue
	if depth > 4 {
		return out
	}
	message := s[name]
	if message == nil {
		return out
	}
	spec := message.fields
	keys := make([]string, 0, len(spec))
	for key := range spec {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		field := spec[key]
		if field.Required && !msg.Has(field.Number) {
			out = append(out, fieldIssue{Field: name + "." + key, Problem: "required_missing", Number: field.Number})
		}
		for _, value := range msg {
			if value.Number != field.Number {
				continue
			}
			if value.Type != wireType(field.Type) {
				out = append(out, fieldIssue{Field: name + "." + key, Problem: "wrong_wire_type", Number: field.Number, ExpectedWire: wireType(field.Type), ActualWire: value.Type})
			} else if field.Type == "string" && !utf8.Valid(value.Data) {
				out = append(out, fieldIssue{Field: name + "." + key, Problem: "invalid_utf8", Number: field.Number})
			} else if field.Type == "message" && field.Message != "" {
				child, err := protocol.Decode(value.Data)
				if err != nil {
					out = append(out, fieldIssue{Field: name + "." + key, Problem: "invalid_nested_wire", Number: field.Number})
				} else {
					out = append(out, s.issues(field.Message, child, depth+1)...)
				}
			}
			if len(out) >= 16 {
				return out[:16]
			}
		}
		if len(out) >= 16 {
			return out[:16]
		}
	}
	return out
}

func structuralHint(data []byte) string {
	if len(data) == 0 {
		return "empty"
	}
	if len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b {
		return "gzip_header"
	}
	if len(data) >= 2 && data[0]&15 == 8 && (uint16(data[0])<<8|uint16(data[1]))%31 == 0 {
		return "zlib_header"
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) != 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
		return "json_like"
	}
	if len(data) >= 16 && len(data)%4 == 0 {
		base64 := true
		for _, char := range data {
			if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '+' || char == '/' || char == '=') {
				base64 = false
				break
			}
		}
		if base64 {
			return "base64_like"
		}
	}
	if asciiForm(data) {
		return "ascii_form_like"
	}
	return "protobuf_or_binary"
}

func asciiForm(data []byte) bool {
	if !bytes.ContainsRune(data, '=') {
		return false
	}
	for _, char := range data {
		if char < 0x20 || char > 0x7e {
			return false
		}
	}
	return true
}

func diagnosticContentType(value string) string {
	value = strings.ToLower(strings.TrimSpace(strings.SplitN(value, ";", 2)[0]))
	switch value {
	case "", "application/octet-stream", "application/x-protobuf", "application/protobuf", "application/x-www-form-urlencoded", "application/json", "text/plain":
		return value
	default:
		return "<other>"
	}
}

func diagnosticContentEncoding(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "":
		return ""
	case "gzip":
		return "gzip"
	case "deflate":
		return "deflate"
	case "identity":
		return "identity"
	default:
		return "<other>"
	}
}
