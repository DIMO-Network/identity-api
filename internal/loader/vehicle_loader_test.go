package loader

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	gmodel "github.com/DIMO-Network/identity-api/graph/model"
	"github.com/DIMO-Network/identity-api/internal/config"
	"github.com/DIMO-Network/identity-api/internal/helpers"
	"github.com/DIMO-Network/identity-api/internal/repositories/base"
	"github.com/DIMO-Network/identity-api/internal/repositories/vehicle"
	"github.com/DIMO-Network/identity-api/internal/services"
	"github.com/DIMO-Network/identity-api/models"
	"github.com/aarondl/null/v8"
	"github.com/aarondl/sqlboiler/v4/boil"
	"github.com/ethereum/go-ethereum/common"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubVehicleDefinitionFetcher struct {
	docs map[string]*services.DeviceDefinitionDoc
	errs map[string]error
}

func (s stubVehicleDefinitionFetcher) GetVehicleDefinitionDoc(_ context.Context, vehicleDID string) (*services.DeviceDefinitionDoc, error) {
	if err := s.errs[vehicleDID]; err != nil {
		return nil, err
	}

	return s.docs[vehicleDID], nil
}

func TestVehicleLoaderBatchGetVehicleByID_OverridesAndPreservesOrder(t *testing.T) {
	ctx := context.Background()
	pdb, cont := helpers.StartContainerDatabase(ctx, t, migrationsDir)
	defer cont.Terminate(t.Context()) //nolint

	var logBuf bytes.Buffer
	logger := zerolog.New(&logBuf)
	settings := config.Settings{
		DIMORegistryChainID: 80001,
		VehicleNFTAddr:      "0x45fbCD3ef7361d156e8b16F5538AE36DEdf61Da8",
		BaseImageURL:        "https://images.example",
		BaseVehicleDataURI:  "https://data.example/vehicles",
	}
	baseRepo := base.NewRepository(pdb, settings, &logger)
	repo := vehicle.New(baseRepo)

	mfr := models.Manufacturer{
		ID:       131,
		Name:     "Toyota",
		Owner:    common.FromHex("0x46a3A41bd932244Dd08186e4c19F1a7E48cbcDf4"),
		MintedAt: time.Now(),
		Slug:     "toyota",
	}
	require.NoError(t, mfr.Insert(ctx, pdb.DBS().Writer, boil.Infer()))

	veh1 := &models.Vehicle{
		ID:             1,
		ManufacturerID: 131,
		OwnerAddress:   common.FromHex("0x46a3A41bd932244Dd08186e4c19F1a7E48cbcDf4"),
		Make:           null.StringFrom("DB Make 1"),
		Model:          null.StringFrom("DB Model 1"),
		Year:           null.IntFrom(2020),
		MintedAt:       time.Now(),
	}
	veh2 := &models.Vehicle{
		ID:             2,
		ManufacturerID: 131,
		OwnerAddress:   common.FromHex("0x46a3A41bd932244Dd08186e4c19F1a7E48cbcDf4"),
		Make:           null.StringFrom("DB Make 2"),
		Model:          null.StringFrom("DB Model 2"),
		Year:           null.IntFrom(2021),
		MintedAt:       time.Now(),
	}
	require.NoError(t, veh1.Insert(ctx, pdb.DBS().Writer, boil.Infer()))
	require.NoError(t, veh2.Insert(ctx, pdb.DBS().Writer, boil.Infer()))

	veh1API, err := repo.ToAPI(veh1, "https://images.example/vehicle/1/image", "https://data.example/vehicles/1")
	require.NoError(t, err)
	veh2API, err := repo.ToAPI(veh2, "https://images.example/vehicle/2/image", "https://data.example/vehicles/2")
	require.NoError(t, err)

	_, _ = veh1API, veh2API
	loader := NewVehicleLoader(repo, &logger)

	results := loader.BatchGetVehicleByID(ctx, []int{2, 1, 2})
	require.Len(t, results, 3)

	// The vehicle loader returns DB definitions; the fetch-api overlay happens only in the
	// Vehicle.definition resolver.
	require.NoError(t, results[0].Error)
	assert.Equal(t, 2, results[0].Data.TokenID)
	assert.Equal(t, "DB Make 2", *results[0].Data.Definition.Make)
	assert.Equal(t, "DB Model 2", *results[0].Data.Definition.Model)
	assert.Equal(t, 2021, *results[0].Data.Definition.Year)

	require.NoError(t, results[1].Error)
	assert.Equal(t, 1, results[1].Data.TokenID)
	assert.Equal(t, "DB Make 1", *results[1].Data.Definition.Make)

	require.NoError(t, results[2].Error)
	assert.Equal(t, 2, results[2].Data.TokenID)
}

func TestVehicleDefinitionLoader_PreservesOrderAndFallsBackOnError(t *testing.T) {
	var logBuf bytes.Buffer
	logger := zerolog.New(&logBuf)
	l := NewVehicleDefinitionLoader(stubVehicleDefinitionFetcher{
		docs: map[string]*services.DeviceDefinitionDoc{
			"did:a": {ID: "fetch-a", Make: "Make A"},
			"did:b": {ID: "fetch-b", Make: "Make B"},
		},
		errs: map[string]error{"did:err": errors.New("boom")},
	}, &logger)

	results := l.BatchGetVehicleDefinitionDocs(context.Background(), []string{"did:b", "did:err", "did:none", "did:a", ""})
	require.Len(t, results, 5)
	require.NotNil(t, results[0].Data)
	assert.Equal(t, "fetch-b", results[0].Data.ID)
	assert.Nil(t, results[1].Data)
	assert.NoError(t, results[1].Error)
	assert.Nil(t, results[2].Data)
	require.NotNil(t, results[3].Data)
	assert.Equal(t, "fetch-a", results[3].Data.ID)
	assert.Nil(t, results[4].Data)
	assert.True(t, strings.Contains(logBuf.String(), "fetch-api definition lookup failed, using DB values"))
}

func TestVehicleDefinitionLoader_NoFetcher(t *testing.T) {
	results := NewVehicleDefinitionLoader(nil, nil).BatchGetVehicleDefinitionDocs(context.Background(), []string{"did:a"})
	require.Len(t, results, 1)
	assert.Nil(t, results[0].Data)
	assert.NoError(t, results[0].Error)
}

func TestOverlayVehicleDefinition(t *testing.T) {
	mk, mdl, yr := "DB Make", "DB Model", 2020
	def := &gmodel.Definition{Make: &mk, Model: &mdl, Year: &yr}

	assert.Same(t, def, OverlayVehicleDefinition(def, nil))

	got := OverlayVehicleDefinition(def, &services.DeviceDefinitionDoc{ID: "fetch-1", Make: "Fetch Make", Year: 2030})
	assert.Equal(t, "fetch-1", *got.ID)
	assert.Equal(t, "Fetch Make", *got.Make)
	assert.Equal(t, "DB Model", *got.Model)
	assert.Equal(t, 2030, *got.Year)
	// The input is never modified.
	assert.Nil(t, def.ID)
	assert.Equal(t, "DB Make", *def.Make)
	assert.Equal(t, 2020, *def.Year)
}
