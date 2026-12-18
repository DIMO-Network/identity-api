package types

import (
	"context"
	"errors"
	"testing"

	"github.com/99designs/gqlgen/graphql"
	"github.com/DIMO-Network/server-garage/pkg/gql/errorhandler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

func TestUnmarshalErrorsAreBadInput(t *testing.T) {
	t.Parallel()

	for name, unmarshal := range map[string]func(context.Context, any) error{
		"address":     func(ctx context.Context, v any) error { _, err := UnmarshalAddress(ctx, v); return err },
		"bytes":       func(ctx context.Context, v any) error { _, err := UnmarshalBytes(ctx, v); return err },
		"big int":     func(ctx context.Context, v any) error { _, err := UnmarshalBigInt(ctx, v); return err },
		"big decimal": func(ctx context.Context, v any) error { _, err := UnmarshalBigDecimal(ctx, v); return err },
	} {
		for _, in := range []any{"@@", 12} {
			err := unmarshal(context.Background(), in)
			require.Error(t, err, "%s %v", name, in)
			gqlErr, ok := errors.AsType[*gqlerror.Error](err)
			require.True(t, ok, "%s %v: %T", name, in, err)
			assert.Equal(t, errorhandler.CodeBadUserInput, gqlErr.Extensions["code"], "%s %v", name, in)
		}
	}
}

func TestUnmarshalErrorNamesTheInput(t *testing.T) {
	t.Parallel()

	ctx := graphql.WithPathContext(context.Background(), graphql.NewPathWithField("filterBy"))
	ctx = graphql.WithPathContext(ctx, graphql.NewPathWithField("owner"))
	for _, tc := range []struct {
		ctx  context.Context
		want string
	}{
		{ctx, "owner: not a valid hex address"},
		{context.Background(), "not a valid hex address"},
	} {
		_, err := UnmarshalAddress(tc.ctx, "0x123")
		gqlErr, ok := errors.AsType[*gqlerror.Error](err)
		require.True(t, ok, "%T", err)
		assert.Equal(t, tc.want, gqlErr.Message)
	}
}
