// Package types holds identity-api's custom GraphQL scalars. Their parse
// errors are the caller's fault, so they are coded BAD_USER_INPUT: clients can
// tell them apart, and the error presenter logs them at warn, not error.
package types

import (
	"fmt"
	"io"
	"math/big"
	"strconv"

	"github.com/99designs/gqlgen/graphql"
	"github.com/ericlagergren/decimal"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"

	"github.com/DIMO-Network/identity-api/internal/apierr"
)

var zeroAddress common.Address

func MarshalAddress(addr common.Address) graphql.Marshaler {
	return graphql.WriterFunc(func(w io.Writer) {
		_, _ = io.WriteString(w, strconv.Quote(addr.Hex()))
	})
}

func UnmarshalAddress(v interface{}) (common.Address, error) {
	s, ok := v.(string)
	if !ok {
		return zeroAddress, apierr.BadInputf("type %T not a string", v)
	}

	if !common.IsHexAddress(s) {
		return zeroAddress, apierr.BadInput("not a valid hex address")
	}

	return common.HexToAddress(s), nil
}

func MarshalBytes(b []byte) graphql.Marshaler {
	return graphql.WriterFunc(func(w io.Writer) {
		_, _ = io.WriteString(w, strconv.Quote(hexutil.Encode(b)))
	})
}

func UnmarshalBytes(v interface{}) ([]byte, error) {
	s, ok := v.(string)
	if !ok {
		return nil, apierr.BadInputf("type %T not a string", v)
	}

	// TODO(elffjs): A bit hacky. We want the nice feedback from hexutil, but
	// we don't want to require the prefix, so we add it if we think we need it.
	if len(s) < 2 || s[0] != '0' || s[1] != 'x' && s[1] != 'X' {
		s = "0x" + s
	}

	b, err := hexutil.Decode(s)
	if err != nil {
		// hexutil's errors are fixed strings about the input ("hex string of odd length").
		return nil, apierr.BadInput(err.Error())
	}
	return b, nil
}

func MarshalBigInt(x *big.Int) graphql.Marshaler {
	return graphql.WriterFunc(func(w io.Writer) {
		_, _ = io.WriteString(w, strconv.Quote(x.String()))
	})
}

func UnmarshalBigInt(v any) (*big.Int, error) {
	s, ok := v.(string)
	if !ok {
		return nil, apierr.BadInputf("type %T not a string", v)
	}

	x, ok := new(big.Int).SetString(s, 10)
	if !ok {
		return nil, apierr.BadInput("not a valid decimal integer")
	}

	return x, nil
}

func MarshalBigDecimal(x *decimal.Big) graphql.Marshaler {
	return graphql.WriterFunc(func(w io.Writer) {
		_, _ = fmt.Fprintf(w, `"%.2f"`, x)
	})
}

func UnmarshalBigDecimal(v any) (*decimal.Big, error) {
	s, ok := v.(string)
	if !ok {
		return nil, apierr.BadInputf("type %T not a string", v)
	}

	x, ok := new(decimal.Big).SetString(s)
	if !ok {
		return nil, apierr.BadInput("not a valid decimal number")
	}

	return x, nil
}
