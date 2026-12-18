package types

import (
	"errors"
	"testing"

	"github.com/DIMO-Network/server-garage/pkg/gql/errorhandler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

func TestUnmarshalErrorsAreBadInput(t *testing.T) {
	t.Parallel()

	for name, unmarshal := range map[string]func(any) error{
		"address":     func(v any) error { _, err := UnmarshalAddress(v); return err },
		"bytes":       func(v any) error { _, err := UnmarshalBytes(v); return err },
		"big int":     func(v any) error { _, err := UnmarshalBigInt(v); return err },
		"big decimal": func(v any) error { _, err := UnmarshalBigDecimal(v); return err },
	} {
		for _, in := range []any{"@@", 12} {
			err := unmarshal(in)
			require.Error(t, err, "%s %v", name, in)
			gqlErr, ok := errors.AsType[*gqlerror.Error](err)
			require.True(t, ok, "%s %v: %T", name, in, err)
			assert.Equal(t, errorhandler.CodeBadUserInput, gqlErr.Extensions["code"], "%s %v", name, in)
		}
	}
}
