package helpers

import (
	"errors"
	"testing"

	"github.com/DIMO-Network/server-garage/pkg/gql/errorhandler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

// requireInputError checks that err is a BAD_USER_INPUT gqlerror with msg.
func requireInputError(t *testing.T, err error, msg string) {
	t.Helper()
	var gqlErr *gqlerror.Error
	require.True(t, errors.As(err, &gqlErr), "want a gqlerror, got %T: %v", err, err)
	assert.Equal(t, msg, gqlErr.Message)
	assert.Equal(t, errorhandler.CodeBadUserInput, errorhandler.ErrCode(gqlErr))
}

func TestCursorErrorsAreCodedAndClean(t *testing.T) {
	t.Parallel()

	// Not base64, and base64 of something that is not a number: neither the
	// base64 nor the strconv text reaches the caller.
	for _, cur := range []string{"%%%", IDToCursor(1)[:1] + "!", "YWJj"} {
		_, err := CursorToID(cur)
		requireInputError(t, err, "invalid cursor")
	}

	type cursor struct{ ID int }
	_, err := PaginationHelper[cursor]{}.DecodeCursor("%%%")
	requireInputError(t, err, "invalid cursor")
	_, err = PaginationHelper[cursor]{}.DecodeCursor("YWJj")
	requireInputError(t, err, "invalid cursor")

	id, err := CursorToID(IDToCursor(42))
	require.NoError(t, err)
	assert.Equal(t, 42, id)
}

func TestValidateFirstLastErrorsAreCoded(t *testing.T) {
	t.Parallel()

	one, neg, big := 1, -1, 101
	for _, tc := range []struct {
		first, last *int
		msg         string
	}{
		{&one, &one, "pass `first` or `last`, but not both"},
		{&neg, nil, "the value for `first` cannot be negative"},
		{&big, nil, "the value 101 for `first` exceeds the limit 100"},
		{nil, nil, "provide `first` or `last`"},
		{nil, &neg, "the value for `last` cannot be negative"},
		{nil, &big, "the value 101 for `last` exceeds the limit 100"},
	} {
		_, err := ValidateFirstLast(tc.first, tc.last, 100)
		requireInputError(t, err, tc.msg)
	}
}
