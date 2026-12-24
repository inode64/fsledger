package mcpserver

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/inode64/fsledger/internal/fault"
)

const (
	maxAnswer = 256 << 10
	maxText   = 4 << 10
	maxItems  = 100
)

// bounded shortens the lists and texts that grow with the watched trees and says so in truncated. An answer that
// still is too long is refused: only the client knows what it can leave out.
func bounded(answer any) (map[string]any, error) {
	encoded, err := json.Marshal(answer)
	if err != nil {
		return nil, fault.Wrap("encode answer", err)
	}

	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber() // A float64 would round the times in nanoseconds.

	fields := make(map[string]any)

	err = decoder.Decode(&fields)
	if err != nil {
		return nil, fault.Wrap("decode answer", err)
	}

	shortened := false
	for name, value := range fields {
		fields[name] = shorten(value, &shortened)
	}

	if shortened {
		fields["truncated"] = true
	}

	encoded, err = json.Marshal(fields)
	if err != nil {
		return nil, fault.Wrap("encode answer", err)
	}

	if len(encoded) > maxAnswer {
		return nil, fault.New("the answer is too long; ask for one repository, a path or fewer commits")
	}

	return fields, nil
}

func shorten(value any, shortened *bool) any {
	switch item := value.(type) {
	case string:
		if len(item) > maxText {
			*shortened = true

			return strings.ToValidUTF8(item[:maxText], "") + "…"
		}
	case []any:
		if len(item) > maxItems {
			*shortened = true
			item = item[:maxItems]
		}

		for index := range item {
			item[index] = shorten(item[index], shortened)
		}

		return item
	case map[string]any:
		for name := range item {
			item[name] = shorten(item[name], shortened)
		}
	}

	return value
}
