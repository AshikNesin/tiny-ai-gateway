package main

import (
	"encoding/json"
	"fmt"
)

func jsonUnmarshal(raw []byte, v any, name string) error {
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}
