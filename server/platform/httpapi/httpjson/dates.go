package httpjson

import "time"

func OptionalRFC3339(raw string) (*time.Time, error) {
	if raw == "" {
		return nil, nil
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return nil, ErrInvalid
	}
	at = at.UTC()
	return &at, nil
}
