package vehicle

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DIMO-Network/cloudevent"
	gmodel "github.com/DIMO-Network/identity-api/graph/model"
	"github.com/DIMO-Network/identity-api/internal/apierr"
	"github.com/DIMO-Network/identity-api/internal/helpers"
	"github.com/DIMO-Network/identity-api/internal/repositories"
	"github.com/DIMO-Network/identity-api/internal/repositories/base"
	"github.com/DIMO-Network/identity-api/models"
	"github.com/DIMO-Network/mnemonic"
	"github.com/aarondl/null/v8"
	"github.com/aarondl/sqlboiler/v4/queries/qm"
	"github.com/ethereum/go-ethereum/common"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

// TokenPrefix is the prefix for a global token id for vehicles.
const TokenPrefix = "V"

type Repository struct {
	*base.Repository
	chainID         uint64
	contractAddress common.Address
}

// New creates a new vehicle repository.
func New(db *base.Repository) *Repository {
	return &Repository{
		Repository:      db,
		chainID:         uint64(db.Settings.DIMORegistryChainID),
		contractAddress: common.HexToAddress(db.Settings.VehicleNFTAddr),
	}
}

func (r *Repository) createVehiclesResponse(totalCount int64, vehicles models.VehicleSlice, hasNext bool, hasPrevious bool) (*gmodel.VehicleConnection, error) {
	var errList gqlerror.List
	var endCur, startCur *string
	if len(vehicles) != 0 {
		ec := helpers.IDToCursor(vehicles[len(vehicles)-1].ID)
		endCur = &ec

		sc := helpers.IDToCursor(vehicles[0].ID)
		startCur = &sc
	}

	edges := make([]*gmodel.VehicleEdge, len(vehicles))
	nodes := make([]*gmodel.Vehicle, len(vehicles))

	for i, dv := range vehicles {
		var imageURI string

		if dv.ImageURI.Valid {
			imageURI = dv.ImageURI.String
		} else {
			var err error
			imageURI, err = DefaultImageURI(r.Settings.BaseImageURL, dv.ID)
			if err != nil {
				wErr := fmt.Errorf("error getting vehicle image url: %w", err)
				errList = append(errList, apierr.Internal(wErr))
				continue
			}
		}

		dataURI, err := GetVehicleDataURI(r.Settings.BaseVehicleDataURI, dv.ID)
		if err != nil {
			wErr := fmt.Errorf("error getting vehicle data uri: %w", err)
			errList = append(errList, apierr.Internal(wErr))
			continue
		}
		gv, err := r.ToAPI(dv, imageURI, dataURI)
		if err != nil {
			wErr := fmt.Errorf("error converting vehicle to API: %w", err)
			errList = append(errList, apierr.Internal(wErr))
			continue
		}
		edges[i] = &gmodel.VehicleEdge{
			Node:   gv,
			Cursor: helpers.IDToCursor(dv.ID),
		}

		nodes[i] = gv
	}

	res := &gmodel.VehicleConnection{
		Edges: edges,
		Nodes: nodes,
		PageInfo: &gmodel.PageInfo{
			EndCursor:       endCur,
			HasNextPage:     hasNext,
			HasPreviousPage: hasPrevious,
			StartCursor:     startCur,
		},
		TotalCount: int(totalCount),
	}
	if errList != nil {
		return res, errList
	}
	return res, nil
}

// GetVehicles godoc
// @Description gets devices for an owner address
// @Param addr [common.Address] "eth address of owner"
// @Param first [*int] "the number of devices to return per page"
// @Param after [*string] "base64 string representing a device tokenID. This is a pointer to where we start fetching devices from on each page"
// @Param last [*int] "the number of devices to return from previous pages"
// @Param before [*string] "base64 string representing a device tokenID. Pointer to where we start fetching devices from previous pages"
func (r *Repository) GetVehicles(ctx context.Context, first *int, after *string, last *int, before *string, filterBy *gmodel.VehiclesFilter) (*gmodel.VehicleConnection, error) {
	limit, err := helpers.ValidateFirstLast(first, last, base.MaxPageSize)
	if err != nil {
		return nil, err
	}

	// Use limit + 1 to check if there's another page.
	window := idWindow{limit: limit + 1, descending: last == nil}

	if after != nil {
		afterID, err := helpers.CursorToID(*after)
		if err != nil {
			return nil, err
		}
		window.below = &afterID
	}

	if before != nil {
		beforeID, err := helpers.CursorToID(*before)
		if err != nil {
			return nil, err
		}
		window.above = &beforeID
	}

	filterMods := queryModsFromFilters(filterBy)

	countMods, pageMods := filterMods, filterMods
	if filterBy != nil && filterBy.Privileged != nil {
		addr, now := *filterBy.Privileged, time.Now()

		switch {
		case len(filterMods) == 0:
			// The page is contained in the union of each source's own first
			// limit+1 ids, so no source needs to be read further than that.
			countMods = []qm.QueryMod{accessibleTo(addr, now, nil)}
			pageMods = []qm.QueryMod{accessibleTo(addr, now, &window)}
		default:
			// Another filter can discard any number of accessible vehicles, so
			// the whole set is in play. Collecting it first is cheap for most
			// addresses; for the largest it costs more than letting the other
			// filter lead and checking access per row, which the join does.
			large, err := r.accessExceeds(ctx, addr, now, maxUnionAccessRows)
			if err != nil {
				return nil, err
			}
			if large {
				join := accessibleByJoin(addr, now)
				// DISTINCT ON because the joins repeat a vehicle once per
				// matching privilege. SQLBoiler's Count replaces the SELECT
				// list, so the count needs its own DISTINCT.
				countMods = slices.Concat([]qm.QueryMod{qm.Distinct(models.VehicleTableColumns.ID)}, join, filterMods)
				pageMods = slices.Concat([]qm.QueryMod{
					qm.Select("DISTINCT ON (" + models.VehicleTableColumns.ID + ") " + helpers.WithSchema(models.TableNames.Vehicles) + ".*"),
				}, join, filterMods)
			} else {
				countMods = slices.Concat([]qm.QueryMod{accessibleTo(addr, now, nil)}, filterMods)
				pageMods = countMods
			}
		}
	}

	var totalCount int64
	if base.TotalCountRequested(ctx) {
		totalCount, err = models.Vehicles(countMods...).Count(ctx, r.PDB.DBS().Reader)
		if err != nil {
			return nil, err
		}
	}

	// Copy, so that appending below cannot write into countMods or filterMods.
	pageMods = slices.Clone(pageMods)

	if window.below != nil {
		pageMods = append(pageMods, models.VehicleWhere.ID.LT(*window.below))
	}

	if window.above != nil {
		pageMods = append(pageMods, models.VehicleWhere.ID.GT(*window.above))
	}

	pageMods = append(pageMods,
		qm.Limit(window.limit),
		qm.OrderBy(models.VehicleColumns.ID+" "+window.direction()),
	)

	all, err := models.Vehicles(pageMods...).All(ctx, r.PDB.DBS().Reader)
	if err != nil {
		return nil, err
	}

	// We assume that cursors come from real elements.
	hasNext := before != nil
	hasPrevious := after != nil

	if first != nil && len(all) == limit+1 {
		hasNext = true
		all = all[:limit]
	} else if last != nil && len(all) == limit+1 {
		hasPrevious = true
		all = all[:limit]
	}

	if last != nil {
		slices.Reverse(all)
	}

	return r.createVehiclesResponse(totalCount, all, hasNext, hasPrevious)
}

func (r *Repository) GetVehicle(ctx context.Context, tokenID *int, tokenDID *string) (*gmodel.Vehicle, error) {
	if base.CountTrue(tokenID != nil, tokenDID != nil) != 1 {
		return nil, apierr.BadInput("provide exactly one of `tokenID` or `tokenDID`")
	}

	var id int
	switch {
	case tokenID != nil:
		id = *tokenID
	case tokenDID != nil:
		did, err := cloudevent.DecodeERC721DID(*tokenDID)
		if err != nil {
			return nil, apierr.BadInputf("error decoding tokenDID: %v", err)
		}
		if !did.TokenID.IsInt64() {
			return nil, apierr.BadInput("token id is too large")
		}
		id = int(did.TokenID.Int64())
	default:
		return nil, apierr.BadInput("invalid filter")
	}
	v, err := models.FindVehicle(ctx, r.PDB.DBS().Reader, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, repositories.ErrNotFound
		}
		return nil, err
	}
	var imageURI string

	if v.ImageURI.Valid {
		imageURI = v.ImageURI.String
	} else {
		var err error
		imageURI, err = DefaultImageURI(r.Settings.BaseImageURL, v.ID)
		if err != nil {
			return nil, fmt.Errorf("error getting vehicle image url: %w", err)
		}
	}

	dataURI, err := GetVehicleDataURI(r.Settings.BaseVehicleDataURI, v.ID)
	if err != nil {
		return nil, fmt.Errorf("error getting vehicle data uri: %w", err)
	}

	gv, err := r.ToAPI(v, imageURI, dataURI)
	if err != nil {
		return nil, err
	}
	return gv, nil
}

// idWindow describes the page of vehicle ids a query will return.
type idWindow struct {
	// below and above are exclusive bounds on the id, from the after and
	// before cursors.
	below, above *int
	descending   bool
	limit        int
}

func (w idWindow) direction() string {
	if w.descending {
		return "DESC"
	}
	return "ASC"
}

// accessibleTo restricts a vehicles query to the vehicles that addr owns, or
// holds an unexpired privilege or SACD on.
//
// Each of the three sources is read from its own index and the ids are
// combined with UNION, which also removes the duplicates from a vehicle that
// qualifies more than once. When page is not nil each source is cut down to
// the ids that can appear on that page, read in id order; that is only valid
// when the query has no other filter.
func accessibleTo(addr common.Address, now time.Time, page *idWindow) qm.QueryMod {
	sources := []struct {
		sel, table, idCol, cond string
		args                    []any
	}{
		{
			sel:   "SELECT",
			table: models.TableNames.Vehicles,
			idCol: models.VehicleColumns.ID,
			cond:  models.VehicleColumns.OwnerAddress + " = ?",
			args:  []any{addr.Bytes()},
		},
		{
			// An address can hold several privileges on one vehicle.
			sel:   "SELECT DISTINCT",
			table: models.TableNames.Privileges,
			idCol: models.PrivilegeColumns.TokenID,
			cond:  models.PrivilegeColumns.UserAddress + " = ? AND " + models.PrivilegeColumns.ExpiresAt + " > ?",
			args:  []any{addr.Bytes(), now},
		},
		{
			sel:   "SELECT",
			table: models.TableNames.VehicleSacds,
			idCol: models.VehicleSacdColumns.VehicleID,
			cond:  models.VehicleSacdColumns.Grantee + " = ? AND " + models.VehicleSacdColumns.ExpiresAt + " > ?",
			args:  []any{addr.Bytes(), now},
		},
	}

	var (
		sb   strings.Builder
		args []any
	)
	for i, src := range sources {
		if i != 0 {
			sb.WriteString(" UNION ")
		}
		fmt.Fprintf(&sb, "(%s %s FROM %s WHERE %s", src.sel, src.idCol, helpers.WithSchema(src.table), src.cond)
		args = append(args, src.args...)
		if page != nil {
			if page.below != nil {
				fmt.Fprintf(&sb, " AND %s < ?", src.idCol)
				args = append(args, *page.below)
			}
			if page.above != nil {
				fmt.Fprintf(&sb, " AND %s > ?", src.idCol)
				args = append(args, *page.above)
			}
			fmt.Fprintf(&sb, " ORDER BY %s %s LIMIT %d", src.idCol, page.direction(), page.limit)
		}
		sb.WriteString(")")
	}

	return qm.Where(models.VehicleTableColumns.ID+" IN ("+sb.String()+")", args...)
}

// maxUnionAccessRows is the most ownership, privilege and SACD rows an address
// may have for accessibleTo to be combined with other filters. Above it
// accessibleByJoin is used. It is a variable so that tests can exercise both.
var maxUnionAccessRows = 1000

// accessExceeds reports whether addr has more than limit ownership, privilege
// and SACD rows in total. Each source stops counting at limit+1, so the cost
// is bounded however much the address can access.
func (r *Repository) accessExceeds(ctx context.Context, addr common.Address, now time.Time, limit int) (bool, error) {
	capped := func(table, cond string) string {
		return "(SELECT count(*) FROM (SELECT 1 FROM " + helpers.WithSchema(table) + " WHERE " + cond + " LIMIT $3) s)"
	}
	query := "SELECT " +
		capped(models.TableNames.Vehicles, models.VehicleColumns.OwnerAddress+" = $1") + " + " +
		capped(models.TableNames.Privileges, models.PrivilegeColumns.UserAddress+" = $1 AND "+models.PrivilegeColumns.ExpiresAt+" > $2") + " + " +
		capped(models.TableNames.VehicleSacds, models.VehicleSacdColumns.Grantee+" = $1 AND "+models.VehicleSacdColumns.ExpiresAt+" > $2")

	var rows int
	if err := r.PDB.DBS().Reader.QueryRowContext(ctx, query, addr.Bytes(), now, limit+1).Scan(&rows); err != nil {
		return false, fmt.Errorf("error sizing accessible vehicles: %w", err)
	}
	return rows > limit, nil
}

// accessibleByJoin expresses the same restriction as accessibleTo with outer
// joins, so that a query can be led by its other filters, or by the id order,
// and check access for each vehicle it reaches. A vehicle appears once per
// matching privilege, so callers must select distinct vehicles.
func accessibleByJoin(addr common.Address, now time.Time) []qm.QueryMod {
	return []qm.QueryMod{
		qm.LeftOuterJoin(
			helpers.WithSchema(models.TableNames.Privileges) + " ON " + models.VehicleTableColumns.ID + " = " + models.PrivilegeTableColumns.TokenID,
		),
		qm.LeftOuterJoin(
			helpers.WithSchema(models.TableNames.VehicleSacds) + " ON " + models.VehicleTableColumns.ID + " = " + models.VehicleSacdTableColumns.VehicleID,
		),
		qm.Expr(
			models.VehicleWhere.OwnerAddress.EQ(addr.Bytes()),
			qm.Or2(
				qm.Expr(
					models.PrivilegeWhere.UserAddress.EQ(addr.Bytes()),
					models.PrivilegeWhere.ExpiresAt.GT(now),
				),
			),
			qm.Or2(
				qm.Expr(
					models.VehicleSacdWhere.Grantee.EQ(addr.Bytes()),
					models.VehicleSacdWhere.ExpiresAt.GT(now),
				),
			),
		),
	}
}

// queryModsFromFilters returns a slice of query mods from the given filters,
// other than the privileged filter, which accessibleTo handles.
func queryModsFromFilters(filter *gmodel.VehiclesFilter) []qm.QueryMod {
	var queryMods []qm.QueryMod
	if filter == nil {
		return queryMods
	}

	if filter.Make != nil {
		queryMods = append(queryMods, models.VehicleWhere.Make.EQ(null.StringFrom(*filter.Make)))
	}
	if filter.Model != nil {
		queryMods = append(queryMods, models.VehicleWhere.Model.EQ(null.StringFrom(*filter.Model)))
	}
	if filter.Year != nil {
		queryMods = append(queryMods, models.VehicleWhere.Year.EQ(null.IntFrom(*filter.Year)))
	}
	if filter.Owner != nil {
		queryMods = append(queryMods, models.VehicleWhere.OwnerAddress.EQ(filter.Owner.Bytes()))
	}
	if filter.ManufacturerTokenID != nil {
		queryMods = append(queryMods, models.VehicleWhere.ManufacturerID.EQ(*filter.ManufacturerTokenID))
	}
	if filter.DeviceDefinitionID != nil {
		queryMods = append(queryMods, models.VehicleWhere.DeviceDefinitionID.EQ(null.StringFrom(*filter.DeviceDefinitionID)))
	}
	if filter.Connection != nil {
		// A vehicle is linked to a connection through its synthetic device, so join
		// vehicles -> synthetic_devices -> connections and filter on the connection address.
		queryMods = append(queryMods,
			qm.InnerJoin(
				helpers.WithSchema(models.TableNames.SyntheticDevices)+" ON "+
					models.SyntheticDeviceTableColumns.VehicleID+" = "+models.VehicleTableColumns.ID,
			),
			qm.InnerJoin(
				helpers.WithSchema(models.TableNames.Connections)+" ON "+
					models.ConnectionTableColumns.ID+" = "+models.SyntheticDeviceTableColumns.ConnectionID,
			),
			models.ConnectionWhere.Address.EQ(filter.Connection.Bytes()),
		)
	}

	return queryMods
}

// ToAPI converts a vehicle to a corresponding graphql model.
func (r *Repository) ToAPI(v *models.Vehicle, imageURI string, dataURI string) (*gmodel.Vehicle, error) {
	nameList := mnemonic.FromInt32WithObfuscation(int32(v.ID))
	name := strings.Join(nameList, " ")

	globalID, err := base.EncodeGlobalTokenID(TokenPrefix, v.ID)
	if err != nil {
		return nil, fmt.Errorf("error encoding vehicle id: %w", err)
	}

	tokenDID := cloudevent.ERC721DID{
		ChainID:         r.chainID,
		ContractAddress: r.contractAddress,
		TokenID:         new(big.Int).SetInt64(int64(v.ID)),
	}.String()

	out := &gmodel.Vehicle{
		ID:       globalID,
		TokenID:  v.ID,
		TokenDID: tokenDID,
		Owner:    common.BytesToAddress(v.OwnerAddress),
		MintedAt: v.MintedAt,
		Definition: &gmodel.Definition{
			ID:    v.DeviceDefinitionID.Ptr(),
			Make:  v.Make.Ptr(),
			Model: v.Model.Ptr(),
			Year:  v.Year.Ptr(),
		},
		ManufacturerID: v.ManufacturerID,
		Name:           name,
		ImageURI:       imageURI,
		Image:          imageURI,
		DataURI:        dataURI,
	}

	if v.StorageNodeID.Valid {
		out.StorageNodeID = v.StorageNodeID.Bytes
	}

	return out, nil
}

// DefaultImageURI craates a URL for the vehicle image.
func DefaultImageURI(baseURL string, tokenID int) (string, error) {
	tokenStr := strconv.Itoa(tokenID)
	return url.JoinPath(baseURL, "vehicle", tokenStr, "image")
}

func GetVehicleDataURI(baseURL string, tokenID int) (string, error) {
	tokenStr := strconv.Itoa(tokenID)
	return url.JoinPath(baseURL, tokenStr)
}
