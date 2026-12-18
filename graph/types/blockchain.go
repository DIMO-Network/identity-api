package types

import (
	"context"
	"fmt"
	"io"
	"math/big"
	"strconv"

	"github.com/99designs/gqlgen/graphql"
	"github.com/DIMO-Network/identity-api/internal/apierr"
	"github.com/ericlagergren/decimal"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/vektah/gqlparser/v2/ast"
)

// The scalars here take a context so that a bad value can be reported as a
// caller mistake (BAD_USER_INPUT) naming the argument or input field it came
// from, say "owner: not a valid hex address". gqlgen reports these errors
// directly, outside any field interceptor, so an uncoded error would reach the
// caller with its raw text and be logged as an internal error.

var zeroAddress common.Address

// inputError is the coded error for an invalid scalar value at ctx's path.
func inputError(ctx context.Context, msg string) error {
	if name := inputName(graphql.GetPath(ctx)); name != "" {
		msg = name + ": " + msg
	}
	return apierr.BadInput(msg)
}

// inputName is the last named element of path: the argument or input field
// being unmarshalled. List indices are skipped.
func inputName(path ast.Path) string {
	for i := len(path) - 1; i >= 0; i-- {
		if name, ok := path[i].(ast.PathName); ok {
			return string(name)
		}
	}
	return ""
}

// inputString is v as a string, or a coded error if it is not one.
func inputString(ctx context.Context, v any) (string, error) {
	s, ok := v.(string)
	if !ok {
		return "", inputError(ctx, "expected a string")
	}
	return s, nil
}

func quoted(s string) graphql.ContextMarshaler {
	return graphql.ContextWriterFunc(func(_ context.Context, w io.Writer) error {
		_, err := io.WriteString(w, strconv.Quote(s))
		return err
	})
}

func MarshalAddress(addr common.Address) graphql.ContextMarshaler {
	return quoted(addr.Hex())
}

func UnmarshalAddress(ctx context.Context, v any) (common.Address, error) {
	s, err := inputString(ctx, v)
	if err != nil {
		return zeroAddress, err
	}

	if !common.IsHexAddress(s) {
		return zeroAddress, inputError(ctx, "not a valid hex address")
	}

	return common.HexToAddress(s), nil
}

func MarshalBytes(b []byte) graphql.ContextMarshaler {
	return quoted(hexutil.Encode(b))
}

func UnmarshalBytes(ctx context.Context, v any) ([]byte, error) {
	s, err := inputString(ctx, v)
	if err != nil {
		return nil, err
	}

	// TODO(elffjs): A bit hacky. We want the nice feedback from hexutil, but
	// we don't want to require the prefix, so we add it if we think we need it.
	if len(s) < 2 || s[0] != '0' || s[1] != 'x' && s[1] != 'X' {
		s = "0x" + s
	}

	b, err := hexutil.Decode(s)
	if err != nil {
		// hexutil's errors are fixed descriptions of the input ("hex string
		// of odd length"), safe to show.
		return nil, inputError(ctx, "not valid hex bytes: "+err.Error())
	}
	return b, nil
}

func MarshalBigInt(x *big.Int) graphql.ContextMarshaler {
	return quoted(x.String())
}

func UnmarshalBigInt(ctx context.Context, v any) (*big.Int, error) {
	s, err := inputString(ctx, v)
	if err != nil {
		return nil, err
	}

	x, ok := new(big.Int).SetString(s, 10)
	if !ok {
		return nil, inputError(ctx, "not a valid decimal integer")
	}

	return x, nil
}

func MarshalBigDecimal(x *decimal.Big) graphql.ContextMarshaler {
	return graphql.ContextWriterFunc(func(_ context.Context, w io.Writer) error {
		_, err := fmt.Fprintf(w, `"%.2f"`, x)
		return err
	})
}

func UnmarshalBigDecimal(ctx context.Context, v any) (*decimal.Big, error) {
	s, err := inputString(ctx, v)
	if err != nil {
		return nil, err
	}

	x, ok := new(decimal.Big).SetString(s)
	if !ok {
		return nil, inputError(ctx, "not a valid decimal number")
	}

	return x, nil
}
