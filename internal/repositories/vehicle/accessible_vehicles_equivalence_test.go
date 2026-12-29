package vehicle

import (
	"fmt"
	"slices"
	"time"

	gmodel "github.com/DIMO-Network/identity-api/graph/model"
	"github.com/DIMO-Network/identity-api/models"
	"github.com/aarondl/null/v8"
	"github.com/aarondl/sqlboiler/v4/boil"
	"github.com/ethereum/go-ethereum/common"
)

// legacyAccessibleFrom is the privileged filter as it was previously written:
// one pass over vehicles outer joined to privileges and SACDs. It is kept
// here as the reference that the current query must agree with.
const legacyAccessibleFrom = ` FROM identity_api.vehicles
	LEFT JOIN identity_api.privileges ON vehicles.id = privileges.token_id
	LEFT JOIN identity_api.vehicle_sacds ON vehicles.id = vehicle_sacds.vehicle_id
	WHERE (vehicles.owner_address = $1
		OR (privileges.user_address = $1 AND privileges.expires_at > $2)
		OR (vehicle_sacds.grantee = $1 AND vehicle_sacds.expires_at > $2))`

// legacyAccessible runs the reference queries and returns the total count and
// up to limit ids from the window between the cursors.
func (o *AccessibleVehiclesRepoTestSuite) legacyAccessible(addr common.Address, vehicleMake *string, below, above *int, descending bool, limit int) (int, []int) {
	args := []any{addr.Bytes(), time.Now()}
	from := legacyAccessibleFrom
	if vehicleMake != nil {
		args = append(args, *vehicleMake)
		from += fmt.Sprintf(" AND vehicles.make = $%d", len(args))
	}

	var count int
	o.Require().NoError(o.pdb.DBS().Reader.QueryRowContext(o.ctx, "SELECT COUNT(DISTINCT (vehicles.id))"+from, args...).Scan(&count))

	if below != nil {
		args = append(args, *below)
		from += fmt.Sprintf(" AND vehicles.id < $%d", len(args))
	}
	if above != nil {
		args = append(args, *above)
		from += fmt.Sprintf(" AND vehicles.id > $%d", len(args))
	}
	dir := "ASC"
	if descending {
		dir = "DESC"
	}

	rows, err := o.pdb.DBS().Reader.QueryContext(o.ctx,
		fmt.Sprintf("SELECT DISTINCT ON (vehicles.id) vehicles.id%s ORDER BY vehicles.id %s LIMIT %d", from, dir, limit), args...)
	o.Require().NoError(err)
	defer rows.Close() //nolint:errcheck

	ids := []int{}
	for rows.Next() {
		var id int
		o.Require().NoError(rows.Scan(&id))
		ids = append(ids, id)
	}
	o.Require().NoError(rows.Err())
	return count, ids
}

func connectionIDs(conn *gmodel.VehicleConnection) []int {
	ids := make([]int, len(conn.Edges))
	for i, e := range conn.Edges {
		ids[i] = e.Node.TokenID
	}
	return ids
}

// Test_GetAccessibleVehicles_MatchesLegacyQuery walks every page, in both
// directions, for addresses with many owned vehicles, many grants and none,
// and checks ids, order, totalCount and page flags against the reference.
func (o *AccessibleVehiclesRepoTestSuite) Test_GetAccessibleVehicles_MatchesLegacyQuery() {
	var (
		owner   = common.HexToAddress("0x1000000000000000000000000000000000000001")
		grantee = common.HexToAddress("0x2000000000000000000000000000000000000002")
		nobody  = common.HexToAddress("0x3000000000000000000000000000000000000003")
		other   = common.HexToAddress("0x4000000000000000000000000000000000000004")
	)
	const numVehicles = 240

	exec := o.pdb.DBS().Writer
	mfr := models.Manufacturer{ID: 131, Name: "Toyota", Owner: other.Bytes(), MintedAt: time.Now(), Slug: "toyota"}
	o.Require().NoError(mfr.Insert(o.ctx, exec, boil.Infer()))

	now := time.Now().UTC().Truncate(time.Second)
	live, expired := now.Add(time.Hour), now.Add(-time.Hour)
	expiry := func(isExpired bool) time.Time {
		if isExpired {
			return expired
		}
		return live
	}

	for id := 1; id <= numVehicles; id++ {
		v := models.Vehicle{ID: id, OwnerAddress: other.Bytes(), ManufacturerID: 131, Make: honda, MintedAt: now}
		if id%3 == 0 {
			v.OwnerAddress = owner.Bytes()
		}
		if id%2 == 0 {
			v.Make = toyota
		}
		o.Require().NoError(v.Insert(o.ctx, exec, boil.Infer()))

		var privs []models.Privilege
		if id%4 == 0 {
			// Two privileges on one vehicle must still yield it once.
			privs = append(privs,
				models.Privilege{TokenID: id, PrivilegeID: 1, UserAddress: grantee.Bytes(), SetAt: now, ExpiresAt: expiry(id%16 == 0)},
				models.Privilege{TokenID: id, PrivilegeID: 2, UserAddress: grantee.Bytes(), SetAt: now, ExpiresAt: expiry(id%32 == 0)},
			)
		}
		if id%10 == 0 {
			// Overlaps with ownership every 30 ids.
			privs = append(privs, models.Privilege{TokenID: id, PrivilegeID: 1, UserAddress: owner.Bytes(), SetAt: now, ExpiresAt: expiry(id%20 == 0)})
		}
		for _, p := range privs {
			o.Require().NoError(p.Insert(o.ctx, exec, boil.Infer()))
		}

		var sacds []models.VehicleSacd
		if id%5 == 0 {
			// Overlaps with the grantee's privileges every 20 ids.
			sacds = append(sacds, models.VehicleSacd{VehicleID: id, Grantee: grantee.Bytes(), Permissions: "1111", Source: "ipfs://x", CreatedAt: now, ExpiresAt: expiry(id%25 == 0)})
		}
		if id%7 == 0 {
			sacds = append(sacds, models.VehicleSacd{VehicleID: id, Grantee: owner.Bytes(), Permissions: "1111", Source: "ipfs://x", CreatedAt: now, ExpiresAt: expiry(id%14 == 0)})
		}
		for _, s := range sacds {
			o.Require().NoError(s.Insert(o.ctx, exec, boil.Infer()))
		}
	}

	addrs := map[string]common.Address{"owner": owner, "grantee": grantee, "nobody": nobody}
	makes := map[string]*string{"any make": nil, "toyota": null.StringFrom("Toyota").Ptr()}

	for addrName, addr := range addrs {
		for makeName, vehicleMake := range makes {
			for _, pageSize := range []int{1, 7, 100} {
				for _, forward := range []bool{true, false} {
					name := fmt.Sprintf("%s/%s/size %d/forward %t", addrName, makeName, pageSize, forward)
					filter := &gmodel.VehiclesFilter{Privileged: &addr, Make: vehicleMake}

					wantCount, all := o.legacyAccessible(addr, vehicleMake, nil, nil, true, numVehicles)
					o.Len(all, wantCount, name)
					if addrName == "nobody" {
						o.Zero(wantCount, name)
					} else {
						o.NotZero(wantCount, name)
					}

					seen := []int{}
					var cursor *string
					for page := 0; ; page++ {
						o.Require().LessOrEqual(page, numVehicles, name)

						var (
							got          *gmodel.VehicleConnection
							below, above *int
							err          error
						)
						if cursor != nil {
							edge := seen[len(seen)-1]
							if forward {
								below = &edge
							} else {
								above = &edge
							}
						}
						if forward {
							got, err = o.repo.GetVehicles(o.ctx, &pageSize, cursor, nil, nil, filter)
						} else {
							got, err = o.repo.GetVehicles(o.ctx, nil, nil, &pageSize, cursor, filter)
						}
						o.Require().NoError(err, name)

						_, want := o.legacyAccessible(addr, vehicleMake, below, above, forward, pageSize+1)
						more := len(want) > pageSize
						if more {
							want = want[:pageSize]
						}
						walked := slices.Clone(want)
						if !forward {
							// Pages are always returned in descending id order.
							slices.Reverse(want)
						}

						o.Equal(wantCount, got.TotalCount, name)
						o.Equal(want, connectionIDs(got), name)
						if forward {
							o.Equal(more, got.PageInfo.HasNextPage, name)
							o.Equal(cursor != nil, got.PageInfo.HasPreviousPage, name)
						} else {
							o.Equal(more, got.PageInfo.HasPreviousPage, name)
							o.Equal(cursor != nil, got.PageInfo.HasNextPage, name)
						}

						seen = append(seen, walked...)
						if !more {
							break
						}
						if forward {
							cursor = got.PageInfo.EndCursor
						} else {
							cursor = got.PageInfo.StartCursor
						}
					}

					if !forward {
						slices.Reverse(seen)
					}
					o.Equal(all, seen, name)
				}
			}
		}
	}

	// Sanity check on the fixture: the reference itself distinguishes the cases.
	ownerCount, _ := o.legacyAccessible(owner, nil, nil, nil, true, 1)
	granteeCount, _ := o.legacyAccessible(grantee, nil, nil, nil, true, 1)
	o.NotEqual(ownerCount, granteeCount)
}
