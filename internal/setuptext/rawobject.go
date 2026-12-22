package setuptext

import (
	"bytes"
	"encoding/json"

	"github.com/djalmajr/soho/internal/jsonjs"
)

// The hook writers edit a user's JSON file through these raw members: what
// soho does not replace keeps the text it was written with (number text, key
// order, string escapes and duplicate keys). Only the whitespace between
// tokens changes, when the document is rendered.

type rawMember struct {
	key    string
	rawKey json.RawMessage
	value  json.RawMessage
}

// RawObject is one JSON object as its members, in source order.
type RawObject []rawMember

// ParseRawObject splits a JSON object into its members. It is not ok when raw
// is not valid JSON or is not an object.
func ParseRawObject(raw []byte) (RawObject, bool) {
	if !json.Valid(raw) {
		return nil, false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, false
	}
	var object RawObject
	for decoder.More() {
		keyStart := decoder.InputOffset()
		token, err := decoder.Token()
		if err != nil {
			return nil, false
		}
		key, ok := token.(string)
		if !ok {
			return nil, false
		}
		rawKey := bytes.TrimLeft(raw[keyStart:decoder.InputOffset()], ", \t\r\n")
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return nil, false
		}
		object = append(object, rawMember{key: key, rawKey: rawKey, value: value})
	}
	return object, true
}

// Get is the value of the last member named key, which is JSON's usual
// reading of a repeated key.
func (object RawObject) Get(key string) (json.RawMessage, bool) {
	for i := len(object) - 1; i >= 0; i-- {
		if object[i].key == key {
			return object[i].value, true
		}
	}
	return nil, false
}

// Set replaces the value of the last member named key, leaving any earlier
// member of that name as it is, or appends a new member.
func (object *RawObject) Set(key string, value json.RawMessage) {
	for i := len(*object) - 1; i >= 0; i-- {
		if (*object)[i].key == key {
			(*object)[i].value = value
			return
		}
	}
	*object = append(*object, rawMember{key: key, value: value})
}

// Delete removes every member named key: keeping an earlier one would bring
// back a value that the last one had replaced.
func (object *RawObject) Delete(key string) {
	kept := make(RawObject, 0, len(*object))
	for _, member := range *object {
		if member.key != key {
			kept = append(kept, member)
		}
	}
	*object = kept
}

// Encode joins the members again. The result is valid JSON; its whitespace is
// settled by RenderRawDocument.
func (object RawObject) Encode() json.RawMessage {
	var out bytes.Buffer
	out.WriteByte('{')
	for i, member := range object {
		if i > 0 {
			out.WriteByte(',')
		}
		key := member.rawKey
		if key == nil {
			key = rawString(member.key)
		}
		out.Write(key)
		out.WriteByte(':')
		out.Write(member.value)
	}
	out.WriteByte('}')
	return out.Bytes()
}

// ParseRawArray is the elements of an array, each with its own text. null is
// an empty array; any other value is not ok.
func ParseRawArray(raw json.RawMessage) ([]json.RawMessage, bool) {
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil, false
	}
	return items, true
}

// EncodeRawArray joins the elements again without rewriting any of them.
func EncodeRawArray(items []json.RawMessage) json.RawMessage {
	var out bytes.Buffer
	out.WriteByte('[')
	for i, item := range items {
		if i > 0 {
			out.WriteByte(',')
		}
		out.Write(item)
	}
	out.WriteByte(']')
	return out.Bytes()
}

// RawValue reads one value of a parsed document the way jsonjs reads it, for
// the tests that decide what soho owns. An absent value is nil.
func RawValue(raw json.RawMessage) any {
	value, err := jsonjs.Parse(raw)
	if err != nil {
		return nil
	}
	return value
}

// RenderRawDocument is the written form of a document: two spaces of
// indentation and a final newline.
func RenderRawDocument(document RawObject) (string, bool) {
	var result bytes.Buffer
	if json.Indent(&result, document.Encode(), "", "  ") != nil {
		return "", false
	}
	result.WriteByte('\n')
	return result.String(), true
}

// rawString writes a string as jsonjs does: <, > and & stay literal, as the
// generated commands have always been written.
func rawString(value string) json.RawMessage {
	return json.RawMessage(jsonjs.Stringify(value))
}
