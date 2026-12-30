package vehicle

import (
	"cmp"
	"context"
	"fmt"
	"math/big"
	"slices"
	"time"

	"github.com/99designs/gqlgen/graphql"
	gmodel "github.com/DIMO-Network/identity-api/graph/model"
	"github.com/DIMO-Network/identity-api/internal/helpers"
	"github.com/DIMO-Network/identity-api/models"
	"github.com/aarondl/null/v8"
	"github.com/aarondl/sqlboiler/v4/boil"
	"github.com/ethereum/go-ethereum/common"
	"github.com/vektah/gqlparser/v2/ast"
)

// matrixVehicle is what the fixture says about one vehicle, kept in Go so
// that expectations do not come from SQL.
type matrixVehicle struct {
	id         int
	owner      common.Address
	make       string
	connection *common.Address
	// access holds the addresses with an unexpired privilege or SACD.
	access map[common.Address]bool
}

func (v matrixVehicle) matches(f *gmodel.VehiclesFilter) bool {
	if f == nil {
		return true
	}
	if f.Privileged != nil && v.owner != *f.Privileged && !v.access[*f.Privileged] {
		return false
	}
	if f.Owner != nil && v.owner != *f.Owner {
		return false
	}
	if f.Make != nil && v.make != *f.Make {
		return false
	}
	if f.Connection != nil && (v.connection == nil || *v.connection != *f.Connection) {
		return false
	}
	return true
}

// expectedPage applies the connection contract to the fixture: ids strictly
// between the cursors, the first or last size of them, in descending order.
func expectedPage(fixture []matrixVehicle, f *gmodel.VehiclesFilter, size int, forward bool, after, before *int) (total int, ids []int, hasNext, hasPrevious bool) {
	ids = []int{}
	for _, v := range fixture {
		if !v.matches(f) {
			continue
		}
		total++
		if (after == nil || v.id < *after) && (before == nil || v.id > *before) {
			ids = append(ids, v.id)
		}
	}
	slices.SortFunc(ids, func(a, b int) int { return cmp.Compare(b, a) })

	// A cursor is assumed to come from a real element on the other side.
	hasNext, hasPrevious = before != nil, after != nil
	if len(ids) > size {
		if forward {
			hasNext = true
			ids = ids[:size]
		} else {
			hasPrevious = true
			ids = ids[len(ids)-size:]
		}
	}
	return total, ids, hasNext, hasPrevious
}

// Test_GetVehicles_FilterAndCursorMatrix checks every combination of filter,
// direction, page size and cursor pair against expectations computed from the
// fixture, on both ways of resolving the privileged filter.
func (o *AccessibleVehiclesRepoTestSuite) Test_GetVehicles_FilterAndCursorMatrix() {
	var (
		owner   = common.HexToAddress("0x1000000000000000000000000000000000000001")
		grantee = common.HexToAddress("0x2000000000000000000000000000000000000002")
		nobody  = common.HexToAddress("0x3000000000000000000000000000000000000003")
		other   = common.HexToAddress("0x4000000000000000000000000000000000000004")
		connA   = common.HexToAddress("0xa00000000000000000000000000000000000000a")
		connB   = common.HexToAddress("0xb00000000000000000000000000000000000000b")
	)

	exec := o.pdb.DBS().Writer
	now := time.Now().UTC().Truncate(time.Second)
	live, expired := now.Add(time.Hour), now.Add(-time.Hour)

	mfr := models.Manufacturer{ID: 131, Name: "Toyota", Owner: other.Bytes(), MintedAt: now, Slug: "toyota"}
	o.Require().NoError(mfr.Insert(o.ctx, exec, boil.Infer()))
	for i, addr := range []common.Address{connA, connB} {
		conn := models.Connection{Address: addr.Bytes(), Owner: other.Bytes(), MintedAt: now, ID: common.LeftPadBytes([]byte{byte(i + 1)}, 32)}
		o.Require().NoError(conn.Insert(o.ctx, exec, boil.Infer()))
	}

	var fixture []matrixVehicle
	for n := 1; n <= 90; n++ {
		// Ids have gaps, so cursors can point between vehicles.
		v := matrixVehicle{id: 3*n + n%2, owner: other, make: "Honda", access: map[common.Address]bool{}}
		if n%3 == 0 {
			v.owner = owner
		}
		if n%2 == 0 {
			v.make = "Toyota"
		}
		row := models.Vehicle{ID: v.id, OwnerAddress: v.owner.Bytes(), ManufacturerID: 131, Make: null.StringFrom(v.make), MintedAt: now}
		o.Require().NoError(row.Insert(o.ctx, exec, boil.Infer()))

		grant := func(addr common.Address, privilegeIDs []int, privExpiry time.Time, sacd bool, sacdExpiry time.Time) {
			for _, pid := range privilegeIDs {
				p := models.Privilege{TokenID: v.id, PrivilegeID: pid, UserAddress: addr.Bytes(), SetAt: now, ExpiresAt: privExpiry}
				o.Require().NoError(p.Insert(o.ctx, exec, boil.Infer()))
				v.access[addr] = v.access[addr] || privExpiry.After(now)
			}
			if sacd {
				s := models.VehicleSacd{VehicleID: v.id, Grantee: addr.Bytes(), Permissions: "1111", Source: "ipfs://x", CreatedAt: now, ExpiresAt: sacdExpiry}
				o.Require().NoError(s.Insert(o.ctx, exec, boil.Infer()))
				v.access[addr] = v.access[addr] || sacdExpiry.After(now)
			}
		}
		expiry := func(isExpired bool) time.Time {
			if isExpired {
				return expired
			}
			return live
		}
		if n%4 == 0 {
			// Three privileges on one vehicle, and sometimes a SACD as well.
			grant(grantee, []int{1, 2, 3}, expiry(n%16 == 0), n%8 == 0, expiry(n%24 == 0))
		}
		if n%5 == 0 {
			grant(grantee, nil, time.Time{}, n%4 != 0, expiry(n%25 == 0))
		}
		if n%10 == 0 {
			// Sometimes on a vehicle the owner address already owns.
			grant(owner, []int{1}, expiry(n%20 == 0), false, time.Time{})
		}
		if n%7 == 0 {
			grant(owner, nil, time.Time{}, true, expiry(n%14 == 0))
		}

		if n%3 != 2 {
			// Independent of the make, which alternates with n.
			conn, connID := connA, byte(1)
			if n%4 >= 2 {
				conn, connID = connB, 2
			}
			v.connection = &conn
			sd := models.SyntheticDevice{
				ID: v.id, IntegrationID: 1, VehicleID: v.id, MintedAt: now,
				DeviceAddress: common.BigToAddress(big.NewInt(int64(1_000_000 + v.id))).Bytes(),
				ConnectionID:  null.BytesFrom(common.LeftPadBytes([]byte{connID}, 32)),
			}
			o.Require().NoError(sd.Insert(o.ctx, exec, boil.Infer()))
		}
		fixture = append(fixture, v)
	}

	toyotaMake := "Toyota"
	filters := map[string]*gmodel.VehiclesFilter{"none": nil}
	for name, privileged := range map[string]*common.Address{"any": nil, "owner": &owner, "grantee": &grantee, "nobody": &nobody} {
		filters[name+"/unfiltered"] = &gmodel.VehiclesFilter{Privileged: privileged}
		filters[name+"/make"] = &gmodel.VehiclesFilter{Privileged: privileged, Make: &toyotaMake}
		filters[name+"/owner"] = &gmodel.VehiclesFilter{Privileged: privileged, Owner: &owner}
		filters[name+"/connection"] = &gmodel.VehiclesFilter{Privileged: privileged, Connection: &connB}
		filters[name+"/make+connection"] = &gmodel.VehiclesFilter{Privileged: privileged, Make: &toyotaMake, Connection: &connA}
	}

	// nil, between two ids, on an id, above every id.
	cursors := []*int{nil}
	for _, id := range []int{50, fixture[60].id, 10_000} {
		cursors = append(cursors, &id)
	}

	defer func(orig int) { maxUnionAccessRows = orig }(maxUnionAccessRows)

	// 0 sends every address with any access through the join, the default
	// sends every address in this fixture through the union.
	for _, maxUnion := range []int{maxUnionAccessRows, 0} {
		maxUnionAccessRows = maxUnion
		for filterName, filter := range filters {
			nonEmpty := false
			for _, size := range []int{0, 3, 100} {
				for _, forward := range []bool{true, false} {
					for _, after := range cursors {
						for _, before := range cursors {
							name := fmt.Sprintf("max union %d, filter %s, size %d, forward %t, after %v, before %v",
								maxUnion, filterName, size, forward, deref(after), deref(before))

							var afterCur, beforeCur *string
							if after != nil {
								c := helpers.IDToCursor(*after)
								afterCur = &c
							}
							if before != nil {
								c := helpers.IDToCursor(*before)
								beforeCur = &c
							}

							var got *gmodel.VehicleConnection
							var err error
							if forward {
								got, err = o.repo.GetVehicles(o.ctx, &size, afterCur, nil, beforeCur, filter)
							} else {
								got, err = o.repo.GetVehicles(o.ctx, nil, afterCur, &size, beforeCur, filter)
							}
							o.Require().NoError(err, name)

							total, ids, hasNext, hasPrevious := expectedPage(fixture, filter, size, forward, after, before)
							o.Equal(total, got.TotalCount, name)
							o.Equal(ids, connectionIDs(got), name)
							o.Equal(hasNext, got.PageInfo.HasNextPage, name)
							o.Equal(hasPrevious, got.PageInfo.HasPreviousPage, name)
							nonEmpty = nonEmpty || len(ids) > 0
						}
					}
				}
			}
			if filter == nil || filter.Privileged == nil || *filter.Privileged != nobody {
				o.True(nonEmpty, "filter %s never returned a vehicle; the fixture does not exercise it", filterName)
			}
		}
	}
}

func deref(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

// vehiclesFieldCtx is the context a resolver for a connection field receives
// when the operation selects the given fields under it.
func vehiclesFieldCtx(ctx context.Context, selected ...string) context.Context {
	set := make(ast.SelectionSet, len(selected))
	for i, name := range selected {
		set[i] = &ast.Field{Name: name, Alias: name}
	}
	ctx = graphql.WithOperationContext(ctx, &graphql.OperationContext{})
	return graphql.WithFieldContext(ctx, &graphql.FieldContext{
		Field: graphql.CollectedField{Field: &ast.Field{Name: "vehicles"}, Selections: set},
	})
}

// Test_GetVehicles_CountsOnlyWhenSelected checks that the page is the same
// either way and that the count is only produced when it is asked for.
func (o *AccessibleVehiclesRepoTestSuite) Test_GetVehicles_CountsOnlyWhenSelected() {
	owner := common.HexToAddress("0x1000000000000000000000000000000000000001")
	exec := o.pdb.DBS().Writer
	now := time.Now().UTC().Truncate(time.Second)

	mfr := models.Manufacturer{ID: 131, Name: "Toyota", Owner: owner.Bytes(), MintedAt: now, Slug: "toyota"}
	o.Require().NoError(mfr.Insert(o.ctx, exec, boil.Infer()))
	for id := 1; id <= 5; id++ {
		v := models.Vehicle{ID: id, OwnerAddress: owner.Bytes(), ManufacturerID: 131, MintedAt: now}
		o.Require().NoError(v.Insert(o.ctx, exec, boil.Infer()))
	}

	first := 2
	for name, filter := range map[string]*gmodel.VehiclesFilter{"unfiltered": nil, "privileged": {Privileged: &owner}} {
		with, err := o.repo.GetVehicles(vehiclesFieldCtx(o.ctx, "nodes", "totalCount"), &first, nil, nil, nil, filter)
		o.Require().NoError(err, name)
		without, err := o.repo.GetVehicles(vehiclesFieldCtx(o.ctx, "nodes", "pageInfo"), &first, nil, nil, nil, filter)
		o.Require().NoError(err, name)

		o.Equal(5, with.TotalCount, name)
		o.Zero(without.TotalCount, name)
		o.Equal([]int{5, 4}, connectionIDs(with), name)
		o.Equal(connectionIDs(with), connectionIDs(without), name)
		o.Equal(with.PageInfo, without.PageInfo, name)
	}
}
