package contract

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// SQLResult is the data of urn:spindle:sql:2: one read-only query's result.
type SQLResult struct {
	Columns []SQLColumn `json:"columns"`
	Rows    List[[]any] `json:"rows"`
}

// SQLColumn is one result column: its name as SQLite reports it, and the
// declared type of the table column it reads (nil for expressions).
type SQLColumn struct {
	Name     string  `json:"name"`
	DeclType *string `json:"decltype"`
}

// maxSafeInteger is the largest integer a JSON number carries exactly
// (2^53 - 1).
const maxSafeInteger = 1<<53 - 1

// SQLInteger is an INTEGER beyond +-(2^53 - 1), as a decimal string.
type SQLInteger struct {
	Integer string `json:"integer"`
}

// SQLBlob is a BLOB, base64-encoded.
type SQLBlob struct {
	Blob string `json:"blob"`
}

// SQLReal is a REAL, always written with a decimal point or an exponent so
// that it reads back as a REAL.
type SQLReal float64

// MarshalJSON writes r as a JSON number with a decimal point or exponent.
// SQLite's infinities, which JSON cannot hold, are written as SQLite
// renders them as text ("Inf", "-Inf").
func (r SQLReal) MarshalJSON() ([]byte, error) {
	f := float64(r)
	switch {
	case math.IsInf(f, 1):
		return []byte(`"Inf"`), nil
	case math.IsInf(f, -1):
		return []byte(`"-Inf"`), nil
	case math.IsNaN(f):
		return []byte("null"), nil
	}
	b, err := json.Marshal(f)
	if err != nil {
		return nil, err
	}
	if !strings.ContainsAny(string(b), ".eE") {
		b = append(b, ".0"...)
	}
	return b, nil
}

// SQLValue encodes one value as database/sql scans it from SQLite, by
// storage class: NULL as nil, TEXT as a string, INTEGER as a number when
// JSON carries it exactly (else SQLInteger), REAL as SQLReal, BLOB as
// SQLBlob.
func SQLValue(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case int64:
		if x > maxSafeInteger || x < -maxSafeInteger {
			return SQLInteger{Integer: strconv.FormatInt(x, 10)}
		}
		return x
	case float64:
		return SQLReal(x)
	case []byte:
		return SQLBlob{Blob: base64.StdEncoding.EncodeToString(x)}
	case string:
		return x
	case bool:
		if x {
			return int64(1)
		}
		return int64(0)
	case time.Time:
		// The driver parses TEXT read from DATE, DATETIME and TIMESTAMP
		// columns; spindle declares none, so this is only a fallback.
		return x.Format(time.RFC3339Nano)
	}
	return fmt.Sprint(v)
}
