package httpjson

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

const MaxBodyBytes = 32 << 10

var ErrInvalid = errors.New("invalid request")

func Read(w http.ResponseWriter, r *http.Request, value any) error {
	// Give MaxBytesReader the underlying writer so net/http can close an
	// excessive request. The body may still be instrumented by the host.
	for {
		wrapped, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			break
		}
		w = wrapped.Unwrap()
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return ErrInvalid
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return ErrInvalid
	}
	return nil
}

func Write(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func OK(w http.ResponseWriter, body any, err error) error {
	if err != nil {
		return err
	}
	Write(w, http.StatusOK, body)
	return nil
}
