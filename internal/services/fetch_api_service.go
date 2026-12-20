package services

import (
	"context"
	"fmt"

	fetchpb "github.com/DIMO-Network/identity-api/internal/fetchapi"
	"github.com/rs/zerolog"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

// DeviceDefinitionDoc holds the device definition fields stored in the fetch-api.
type DeviceDefinitionDoc struct {
	ID    string
	Make  string
	Model string
	Year  int
}

// FetchAPIService wraps the fetch-api gRPC client.
type FetchAPIService struct {
	client fetchpb.FetchServiceClient
	log    *zerolog.Logger
}

// NewFetchAPIService creates a new FetchAPIService connecting to the given gRPC address.
func NewFetchAPIService(addr string, log *zerolog.Logger) (*FetchAPIService, error) {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, fmt.Errorf("connect to fetch-api at %s: %w", addr, err)
	}
	return &FetchAPIService{
		client: fetchpb.NewFetchServiceClient(conn),
		log:    log,
	}, nil
}

// GetVehicleDefinitionDoc asks fetch-api for the device definition of the vehicle, from its
// latest dimo.document.devicedefinition document. Returns nil, nil when there is none.
// GetDefinition is the one fetch-api RPC that needs no caller token, and it returns these
// fields only.
func (s *FetchAPIService) GetVehicleDefinitionDoc(ctx context.Context, vehicleDID string) (*DeviceDefinitionDoc, error) {
	resp, err := s.client.GetDefinition(ctx, &fetchpb.GetDefinitionRequest{Subject: vehicleDID})
	if err != nil {
		if status.Code(err) == codes.NotFound {
			return nil, nil
		}
		return nil, fmt.Errorf("fetch-api GetDefinition for %s: %w", vehicleDID, err)
	}
	return &DeviceDefinitionDoc{
		ID:    resp.GetDeviceDefinitionId(),
		Make:  resp.GetMake(),
		Model: resp.GetModel(),
		Year:  int(resp.GetYear()),
	}, nil
}
