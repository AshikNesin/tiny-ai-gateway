package logger

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"
	"strconv"
)

// The OTLP logs payload and its two encodings, as groot's exporters send
// them (@opentelemetry/otlp-transformer: logs/internal.ts for JSON,
// logs/protobuf/logs-serializer.ts for protobuf).
//
// Messages and field numbers are those of opentelemetry-proto:
//
//	collector/logs/v1/logs_service.proto
//	  ExportLogsServiceRequest { repeated ResourceLogs resource_logs = 1; }
//	logs/v1/logs.proto
//	  ResourceLogs { Resource resource = 1; repeated ScopeLogs scope_logs = 2; string schema_url = 3; }
//	  ScopeLogs    { InstrumentationScope scope = 1; repeated LogRecord log_records = 2; string schema_url = 3; }
//	  LogRecord    { fixed64 time_unix_nano = 1; SeverityNumber severity_number = 2;
//	                 string severity_text = 3; AnyValue body = 5; repeated KeyValue attributes = 6;
//	                 uint32 dropped_attributes_count = 7; fixed32 flags = 8; bytes trace_id = 9;
//	                 bytes span_id = 10; fixed64 observed_time_unix_nano = 11; string event_name = 12; }
//	resource/v1/resource.proto
//	  Resource     { repeated KeyValue attributes = 1; uint32 dropped_attributes_count = 2; }
//	common/v1/common.proto
//	  AnyValue     { oneof value { string string_value = 1; bool bool_value = 2; int64 int_value = 3;
//	                 double double_value = 4; ArrayValue array_value = 5;
//	                 KeyValueList kvlist_value = 6; bytes bytes_value = 7; } }
//	  ArrayValue   { repeated AnyValue values = 1; }
//	  KeyValueList { repeated KeyValue values = 1; }
//	  KeyValue     { string key = 1; AnyValue value = 2; }
//	  InstrumentationScope { string name = 1; string version = 2; }
//
// Fields are written in the order groot's serializer writes them, so the
// same batch gives the same bytes.

type logRecord struct {
	TimeUnixNano           uint64
	ObservedTimeUnixNano   uint64
	SeverityNumber         int32
	SeverityText           string
	Body                   anyValue
	Attributes             []kv
	DroppedAttributesCount uint32
}

type kv struct {
	Key   string
	Value anyValue
}

type valueKind uint8

const (
	kindEmpty valueKind = iota
	kindString
	kindBool
	kindInt
	kindDouble
	kindArray
	kindKVList
	kindBytes
)

// anyValue is an OTLP AnyValue. A double holding a whole number is sent
// as an int, as groot (a JavaScript number) sends it.
type anyValue struct {
	kind  valueKind
	str   string
	boo   bool
	num   int64
	dbl   float64
	arr   []anyValue
	kvs   []kv
	bytes []byte
}

func stringValue(s string) anyValue     { return anyValue{kind: kindString, str: s} }
func boolValue(b bool) anyValue         { return anyValue{kind: kindBool, boo: b} }
func intValue(i int64) anyValue         { return anyValue{kind: kindInt, num: i} }
func doubleValue(f float64) anyValue    { return anyValue{kind: kindDouble, dbl: f} }
func arrayValue(v ...anyValue) anyValue { return anyValue{kind: kindArray, arr: v} }
func kvlistValue(v ...kv) anyValue      { return anyValue{kind: kindKVList, kvs: v} }
func bytesValue(b []byte) anyValue      { return anyValue{kind: kindBytes, bytes: b} }

// batch is what one export sends: one resource, one scope.
type batch struct {
	Resource []kv
	Scope    string
	Records  []logRecord
}

// ── protobuf ────────────────────────────────────────────────────────────

const (
	wireVarint  = 0
	wireFixed64 = 1
	wireBytes   = 2
)

func appendTag(b []byte, field, wire int) []byte {
	return binary.AppendUvarint(b, uint64(field<<3|wire))
}

func appendString(b []byte, field int, s string) []byte {
	b = appendTag(b, field, wireBytes)
	b = binary.AppendUvarint(b, uint64(len(s)))
	return append(b, s...)
}

func appendMessage(b []byte, field int, msg []byte) []byte {
	b = appendTag(b, field, wireBytes)
	b = binary.AppendUvarint(b, uint64(len(msg)))
	return append(b, msg...)
}

func appendFixed64(b []byte, field int, v uint64) []byte {
	return binary.LittleEndian.AppendUint64(appendTag(b, field, wireFixed64), v)
}

// encodeProtobuf encodes an ExportLogsServiceRequest.
func (bt batch) encodeProtobuf() []byte {
	var resource []byte
	for _, a := range bt.Resource {
		resource = appendMessage(resource, 1, a.protobuf())
	}
	scope := appendString(nil, 1, bt.Scope) // name; no version
	var scopeLogs []byte
	scopeLogs = appendMessage(scopeLogs, 1, scope)
	for _, r := range bt.Records {
		scopeLogs = appendMessage(scopeLogs, 2, r.protobuf())
	}
	var resourceLogs []byte
	resourceLogs = appendMessage(resourceLogs, 1, resource)
	resourceLogs = appendMessage(resourceLogs, 2, scopeLogs)
	return appendMessage(nil, 1, resourceLogs)
}

func (r logRecord) protobuf() []byte {
	b := appendFixed64(nil, 1, r.TimeUnixNano)
	if r.SeverityNumber != 0 {
		b = binary.AppendUvarint(appendTag(b, 2, wireVarint), uint64(r.SeverityNumber))
	}
	if r.SeverityText != "" {
		b = appendString(b, 3, r.SeverityText)
	}
	b = appendMessage(b, 5, r.Body.protobuf())
	for _, a := range r.Attributes {
		b = appendMessage(b, 6, a.protobuf())
	}
	if r.DroppedAttributesCount > 0 {
		b = binary.AppendUvarint(appendTag(b, 7, wireVarint), uint64(r.DroppedAttributesCount))
	}
	return appendFixed64(b, 11, r.ObservedTimeUnixNano)
}

func (a kv) protobuf() []byte {
	return appendMessage(appendString(nil, 1, a.Key), 2, a.Value.protobuf())
}

// protobuf encodes the AnyValue message's content.
func (v anyValue) protobuf() []byte {
	switch v.kind {
	case kindString:
		return appendString(nil, 1, v.str)
	case kindBool:
		n := uint64(0)
		if v.boo {
			n = 1
		}
		return binary.AppendUvarint(appendTag(nil, 2, wireVarint), n)
	case kindInt:
		return binary.AppendUvarint(appendTag(nil, 3, wireVarint), uint64(v.num))
	case kindDouble:
		// groot: Number.isInteger(n) && -2^63 <= n < 2^63 is an int.
		if v.dbl == math.Trunc(v.dbl) && v.dbl >= -(1<<63) && v.dbl < 1<<63 {
			return binary.AppendUvarint(appendTag(nil, 3, wireVarint), uint64(int64(v.dbl)))
		}
		bits := math.Float64bits(v.dbl)
		if math.IsNaN(v.dbl) {
			bits = 0x7ff8000000000000 // JavaScript's one NaN
		}
		return appendFixed64(nil, 4, bits)
	case kindArray:
		var list []byte
		for _, e := range v.arr {
			list = appendMessage(list, 1, e.protobuf())
		}
		return appendMessage(nil, 5, list)
	case kindKVList:
		var list []byte
		for _, e := range v.kvs {
			list = appendMessage(list, 1, e.protobuf())
		}
		return appendMessage(nil, 6, list)
	case kindBytes:
		return appendMessage(nil, 7, v.bytes)
	}
	return nil
}

// ── JSON ────────────────────────────────────────────────────────────────

// encodeJSON encodes an ExportLogsServiceRequest in OTLP/JSON, with the
// keys and number forms groot's JSON exporter writes.
func (bt batch) encodeJSON() []byte {
	var b bytes.Buffer
	b.WriteString(`{"resourceLogs":[{"resource":{"attributes":`)
	writeKVs(&b, bt.Resource)
	b.WriteString(`},"scopeLogs":[{"scope":{"name":`)
	writeJSONString(&b, bt.Scope)
	b.WriteString(`},"logRecords":[`)
	for i, r := range bt.Records {
		if i > 0 {
			b.WriteByte(',')
		}
		r.writeJSON(&b)
	}
	b.WriteString(`]}]}]}`)
	return b.Bytes()
}

func (r logRecord) writeJSON(b *bytes.Buffer) {
	b.WriteString(`{"timeUnixNano":"`)
	b.WriteString(strconv.FormatUint(r.TimeUnixNano, 10))
	b.WriteString(`","observedTimeUnixNano":"`)
	b.WriteString(strconv.FormatUint(r.ObservedTimeUnixNano, 10))
	b.WriteString(`","severityNumber":`)
	b.WriteString(strconv.Itoa(int(r.SeverityNumber)))
	b.WriteString(`,"severityText":`)
	writeJSONString(b, r.SeverityText)
	b.WriteString(`,"body":`)
	r.Body.writeJSON(b)
	b.WriteString(`,"attributes":`)
	writeKVs(b, r.Attributes)
	if r.DroppedAttributesCount > 0 {
		b.WriteString(`,"droppedAttributesCount":`)
		b.WriteString(strconv.FormatUint(uint64(r.DroppedAttributesCount), 10))
	}
	b.WriteByte('}')
}

func writeKVs(b *bytes.Buffer, kvs []kv) {
	b.WriteByte('[')
	for i, a := range kvs {
		if i > 0 {
			b.WriteByte(',')
		}
		a.writeJSON(b)
	}
	b.WriteByte(']')
}

func (a kv) writeJSON(b *bytes.Buffer) {
	b.WriteString(`{"key":`)
	writeJSONString(b, a.Key)
	b.WriteString(`,"value":`)
	a.Value.writeJSON(b)
	b.WriteByte('}')
}

const maxSafeInteger = 1<<53 - 1

func (v anyValue) writeJSON(b *bytes.Buffer) {
	switch v.kind {
	case kindString:
		b.WriteString(`{"stringValue":`)
		writeJSONString(b, v.str)
	case kindBool:
		b.WriteString(`{"boolValue":` + strconv.FormatBool(v.boo))
	case kindInt:
		// groot writes the number itself; OTLP/JSON readers take a number
		// or a string for an int64.
		b.WriteString(`{"intValue":` + strconv.FormatInt(v.num, 10))
	case kindDouble:
		switch {
		case v.dbl == math.Trunc(v.dbl) && math.Abs(v.dbl) <= maxSafeInteger:
			// groot: Number.isSafeInteger(n) is an int.
			b.WriteString(`{"intValue":` + strconv.FormatInt(int64(v.dbl), 10))
		case math.IsNaN(v.dbl):
			b.WriteString(`{"doubleValue":"NaN"`)
		case math.IsInf(v.dbl, 1):
			b.WriteString(`{"doubleValue":"Infinity"`)
		case math.IsInf(v.dbl, -1):
			b.WriteString(`{"doubleValue":"-Infinity"`)
		default:
			raw, _ := json.Marshal(v.dbl) // finite: cannot fail
			b.WriteString(`{"doubleValue":`)
			b.Write(raw)
		}
	case kindArray:
		b.WriteString(`{"arrayValue":{"values":[`)
		for i, e := range v.arr {
			if i > 0 {
				b.WriteByte(',')
			}
			e.writeJSON(b)
		}
		b.WriteString(`]}`)
	case kindKVList:
		b.WriteString(`{"kvlistValue":{"values":`)
		writeKVs(b, v.kvs)
		b.WriteByte('}')
	case kindBytes:
		b.WriteString(`{"bytesValue":"` + base64.StdEncoding.EncodeToString(v.bytes) + `"`)
	default:
		b.WriteByte('{')
	}
	b.WriteByte('}')
}

// writeJSONString writes s as JSON.stringify does (no HTML escaping).
func writeJSONString(b *bytes.Buffer, s string) {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string cannot fail
	b.Write(bytes.TrimSuffix(out.Bytes(), []byte("\n")))
}
