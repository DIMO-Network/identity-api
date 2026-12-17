package helpers

import (
	"bytes"
	"encoding/base64"

	"github.com/DIMO-Network/identity-api/internal/apierr"
	"github.com/vmihailenco/msgpack/v5"
)

type PaginationHelper[T any] struct{}

func (p PaginationHelper[T]) EncodeCursor(cursor T) (string, error) {
	var b bytes.Buffer
	e := msgpack.NewEncoder(&b)
	e.UseArrayEncodedStructs(true)

	if err := e.Encode(cursor); err != nil {
		return "", err
	}

	return base64.StdEncoding.EncodeToString(b.Bytes()), nil
}

func (p PaginationHelper[T]) DecodeCursor(cursor string) (*T, error) {
	bl, err := base64.StdEncoding.DecodeString(cursor)
	if err != nil {
		return nil, errInvalidCursor()
	}

	var res T

	if err := msgpack.Unmarshal(bl, &res); err != nil {
		return nil, errInvalidCursor()
	}

	return &res, nil
}

// ValidateFirstLast checks the `first` and `last` pagination arguments and
// returns the page size. Its errors are coded BAD_USER_INPUT.
func ValidateFirstLast(first, last *int, maxPageSize int) (int, error) {
	var limit int

	if first != nil {
		if last != nil {
			return 0, apierr.BadInput("pass `first` or `last`, but not both")
		}
		if *first < 0 {
			return 0, apierr.BadInput("the value for `first` cannot be negative")
		}
		if *first > maxPageSize {
			return 0, apierr.BadInputf("the value %d for `first` exceeds the limit %d", *first, maxPageSize)
		}
		limit = *first
	} else {
		if last == nil {
			return 0, apierr.BadInput("provide `first` or `last`")
		}
		if *last < 0 {
			return 0, apierr.BadInput("the value for `last` cannot be negative")
		}
		if *last > maxPageSize {
			return 0, apierr.BadInputf("the value %d for `last` exceeds the limit %d", *last, maxPageSize)
		}
		limit = *last
	}

	return limit, nil
}
