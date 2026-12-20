package services

import (
	"context"
	"errors"
	"testing"

	fetchpb "github.com/DIMO-Network/identity-api/internal/fetchapi"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type stubFetchClient struct {
	fetchpb.FetchServiceClient
	resp *fetchpb.GetDefinitionResponse
	err  error
	got  string
}

func (s *stubFetchClient) GetDefinition(_ context.Context, in *fetchpb.GetDefinitionRequest, _ ...grpc.CallOption) (*fetchpb.GetDefinitionResponse, error) {
	s.got = in.GetSubject()
	return s.resp, s.err
}

func TestGetVehicleDefinitionDoc(t *testing.T) {
	const did = "did:erc721:137:0xbA5738a18d83D41847dfFbDC6101d37C69c9B0cF:42"

	t.Run("found", func(t *testing.T) {
		c := &stubFetchClient{resp: &fetchpb.GetDefinitionResponse{DeviceDefinitionId: "ford_f-150_2021", Make: "Ford", Model: "F-150", Year: 2021}}
		doc, err := (&FetchAPIService{client: c}).GetVehicleDefinitionDoc(context.Background(), did)
		require.NoError(t, err)
		require.Equal(t, did, c.got)
		require.Equal(t, &DeviceDefinitionDoc{ID: "ford_f-150_2021", Make: "Ford", Model: "F-150", Year: 2021}, doc)
	})
	t.Run("not found is nil", func(t *testing.T) {
		c := &stubFetchClient{err: status.Error(codes.NotFound, "no device definition document")}
		doc, err := (&FetchAPIService{client: c}).GetVehicleDefinitionDoc(context.Background(), did)
		require.NoError(t, err)
		require.Nil(t, doc)
	})
	t.Run("other errors surface", func(t *testing.T) {
		c := &stubFetchClient{err: errors.New("unavailable")}
		_, err := (&FetchAPIService{client: c}).GetVehicleDefinitionDoc(context.Background(), did)
		require.Error(t, err)
	})
}
