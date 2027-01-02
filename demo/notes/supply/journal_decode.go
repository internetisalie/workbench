package supply

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"

	"github.com/internetisalie/workbench/demo/notes"
)

const (
	maxJournalName        = 128
	journalLineFeed       = '\n'
	journalCarriageReturn = '\r'
)

func parseJournalData(path string, data []byte) ([]entry, int64, error) {
	var entries []entry
	var offset int64
	lineNo := 0
	for offset < int64(len(data)) {
		idx := bytes.IndexByte(data[offset:], journalLineFeed)
		if idx < 0 {
			if bytes.IndexByte(data[offset:], journalCarriageReturn) >= 0 {
				return nil, 0, fmt.Errorf("%s, line %d: bare carriage return in trailing line", path, lineNo+1)
			}
			break
		}
		lineNo++
		e, err := parseJournalLine(data[offset : offset+int64(idx)])
		if err != nil {
			return nil, 0, fmt.Errorf("%s, line %d: %w", path, lineNo, err)
		}
		entries = append(entries, e)
		offset += int64(idx) + 1
	}
	return entries, offset, nil
}

func parseJournalLine(rawLine []byte) (entry, error) {
	line := trimSingleCR(rawLine)
	if bytes.IndexByte(line, journalCarriageReturn) >= 0 {
		return entry{}, errors.New("bare carriage return")
	}
	if len(bytes.TrimSpace(line)) == 0 {
		return entry{}, errors.New("empty line")
	}
	if !utf8.Valid(line) {
		return entry{}, errors.New("invalid UTF-8")
	}
	fields, err := decodeSingleObject(line)
	if err != nil {
		return entry{}, err
	}
	return decodeEntryFields(fields)
}

func trimSingleCR(line []byte) []byte {
	if len(line) > 0 && line[len(line)-1] == journalCarriageReturn {
		return line[:len(line)-1]
	}
	return line
}

func decodeSingleObject(raw []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("decode JSON object: %w", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, errors.New("expected JSON object")
	}
	fields, err := readObjectMembers(dec)
	if err != nil {
		return nil, err
	}
	if err := ensureEndOfJSON(dec); err != nil {
		return nil, err
	}
	return fields, nil
}

func readObjectMembers(dec *json.Decoder) (map[string]json.RawMessage, error) {
	fields := map[string]json.RawMessage{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("read object key: %w", err)
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, errors.New("object key is not a string")
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, fmt.Errorf("read member %q: %w", key, err)
		}
		fields[key] = val
	}
	return closeObject(dec, fields)
}

func closeObject(dec *json.Decoder, fields map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("close JSON object: %w", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '}' {
		return nil, errors.New("expected end of JSON object")
	}
	return fields, nil
}

func ensureEndOfJSON(dec *json.Decoder) error {
	_, err := dec.Token()
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("trailing data: %w", err)
	}
	return errors.New("unexpected trailing JSON value")
}

func decodeEntryFields(fields map[string]json.RawMessage) (entry, error) {
	reqFields, err := decodeRequiredObject(fields, "request")
	if err != nil {
		return entry{}, err
	}
	noteFields, err := decodeRequiredObject(fields, "note")
	if err != nil {
		return entry{}, err
	}
	req, err := decodeRequestFields(reqFields)
	if err != nil {
		return entry{}, err
	}
	note, err := decodeNoteFields(noteFields)
	if err != nil {
		return entry{}, err
	}
	return entry{Request: req, Note: note}, nil
}

func decodeRequiredObject(fields map[string]json.RawMessage, key string) (map[string]json.RawMessage, error) {
	raw, ok := fields[key]
	if !ok {
		return nil, fmt.Errorf("missing %s", key)
	}
	if isJSONNull(raw) {
		return nil, fmt.Errorf("null %s", key)
	}
	obj, err := decodeSingleObject(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid %s: %w", key, err)
	}
	return obj, nil
}

func decodeRequestFields(fields map[string]json.RawMessage) (notes.Request, error) {
	number, err := decodeRequiredString(fields, "number", "request.number")
	if err != nil {
		return notes.Request{}, err
	}
	id, err := decodeOptionalString(fields, "id", "request.id")
	if err != nil {
		return notes.Request{}, err
	}
	text, err := decodeRequiredString(fields, "text", "request.text")
	if err != nil {
		return notes.Request{}, err
	}
	req := notes.Request{Number: number, ID: id, Text: text}
	if err := checkRequestBounds(req); err != nil {
		return notes.Request{}, err
	}
	return req, nil
}

func checkRequestBounds(req notes.Request) error {
	if len(req.Number) > maxJournalName {
		return fmt.Errorf("request.number exceeds %d bytes", maxJournalName)
	}
	if len(req.ID) > maxJournalName {
		return fmt.Errorf("request.id exceeds %d bytes", maxJournalName)
	}
	if len(req.Text) > notes.MaxText {
		return fmt.Errorf("request.text exceeds %d bytes", notes.MaxText)
	}
	if err := req.Check(); err != nil {
		return fmt.Errorf("request: %w", err)
	}
	return nil
}

func decodeNoteFields(fields map[string]json.RawMessage) (notes.Note, error) {
	id, err := decodeRequiredString(fields, "id", "note.id")
	if err != nil {
		return notes.Note{}, err
	}
	text, err := decodeRequiredString(fields, "text", "note.text")
	if err != nil {
		return notes.Note{}, err
	}
	if len(id) > maxJournalName {
		return notes.Note{}, fmt.Errorf("note.id exceeds %d bytes", maxJournalName)
	}
	if len(text) > notes.MaxText {
		return notes.Note{}, fmt.Errorf("note.text exceeds %d bytes", notes.MaxText)
	}
	return notes.Note{ID: id, Text: text}, nil
}

func decodeRequiredString(fields map[string]json.RawMessage, key, label string) (string, error) {
	raw, ok := fields[key]
	if !ok {
		return "", fmt.Errorf("missing %s", label)
	}
	if isJSONNull(raw) {
		return "", fmt.Errorf("null %s", label)
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", fmt.Errorf("invalid %s: %w", label, err)
	}
	if value == "" {
		return "", fmt.Errorf("empty %s", label)
	}
	return value, nil
}

func decodeOptionalString(fields map[string]json.RawMessage, key, label string) (string, error) {
	raw, ok := fields[key]
	if !ok || isJSONNull(raw) {
		return "", nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", fmt.Errorf("invalid %s: %w", label, err)
	}
	return value, nil
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}
