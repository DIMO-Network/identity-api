package loader

import (
	"context"
	"sync"

	"github.com/DIMO-Network/identity-api/graph/model"
	"github.com/DIMO-Network/identity-api/internal/services"
	"github.com/graph-gophers/dataloader/v7"
	"github.com/rs/zerolog"
)

const vehicleDefinitionFetchConcurrency = 8

type VehicleDefinitionFetcher interface {
	GetVehicleDefinitionDoc(ctx context.Context, vehicleDID string) (*services.DeviceDefinitionDoc, error)
}

// OverlayVehicleDefinition returns def with the non-empty fields of doc laid over it. It never
// modifies def. A nil doc leaves def as it is.
func OverlayVehicleDefinition(def *model.Definition, doc *services.DeviceDefinitionDoc) *model.Definition {
	if doc == nil {
		return def
	}
	out := model.Definition{}
	if def != nil {
		out = *def
	}
	if doc.ID != "" {
		out.ID = &doc.ID
	}
	if doc.Make != "" {
		out.Make = &doc.Make
	}
	if doc.Model != "" {
		out.Model = &doc.Model
	}
	if doc.Year != 0 {
		out.Year = &doc.Year
	}
	return &out
}

// GetVehicleDefinitionDoc returns the fetch-api device definition document for a vehicle DID
// through the request's batched loader, or nil when there is none, no fetcher is configured,
// or the lookup failed (failures are logged; callers keep the DB values).
func GetVehicleDefinitionDoc(ctx context.Context, vehicleDID string) *services.DeviceDefinitionDoc {
	loaders, ok := ctx.Value(dataLoadersKey).(*Loaders)
	if !ok || loaders.VehicleDefinitionByDID == nil || vehicleDID == "" {
		return nil
	}
	doc, _ := loaders.VehicleDefinitionByDID.Load(ctx, vehicleDID)()
	return doc
}

// VehicleDefinitionLoader batches the definition lookups of one request. Each key is looked
// up once, at most vehicleDefinitionFetchConcurrency at a time.
type VehicleDefinitionLoader struct {
	fetcher VehicleDefinitionFetcher
	log     *zerolog.Logger
}

func NewVehicleDefinitionLoader(fetcher VehicleDefinitionFetcher, log *zerolog.Logger) *VehicleDefinitionLoader {
	return &VehicleDefinitionLoader{fetcher: fetcher, log: log}
}

// BatchGetVehicleDefinitionDocs looks up the documents for vehicleDIDs. A failed lookup yields
// a nil document (logged), never an error, so the definition falls back to DB values.
func (l *VehicleDefinitionLoader) BatchGetVehicleDefinitionDocs(ctx context.Context, vehicleDIDs []string) []*dataloader.Result[*services.DeviceDefinitionDoc] {
	results := make([]*dataloader.Result[*services.DeviceDefinitionDoc], len(vehicleDIDs))
	for i := range results {
		results[i] = &dataloader.Result[*services.DeviceDefinitionDoc]{}
	}
	if l.fetcher == nil {
		return results
	}

	sem := make(chan struct{}, vehicleDefinitionFetchConcurrency)
	var wg sync.WaitGroup
	for i, vehicleDID := range vehicleDIDs {
		if vehicleDID == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()

			doc, err := l.fetcher.GetVehicleDefinitionDoc(ctx, vehicleDID)
			if err != nil {
				if l.log != nil {
					l.log.Warn().Err(err).Str("vehicleDID", vehicleDID).Msg("fetch-api definition lookup failed, using DB values")
				}
				return
			}
			results[i].Data = doc
		}()
	}
	wg.Wait()
	return results
}
