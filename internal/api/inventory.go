package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/inventory"
)

// inventoryError answers the inventory's refusals with their status.
func inventoryError(err error) error {
	switch {
	case errors.Is(err, inventory.ErrInvalid):
		return fail(http.StatusUnprocessableEntity, err)
	case errors.Is(err, inventory.ErrInUse):
		return fail(http.StatusConflict, err)
	case errors.Is(err, inventory.ErrNotFound):
		return fail(http.StatusNotFound, err)
	}
	return err
}

// ListPlaces lists the places the admins define.
func (s *Server) ListPlaces(ctx context.Context, _ ListPlacesRequestObject) (ListPlacesResponseObject, error) {
	list, err := s.Inventory.Places(ctx)
	if err != nil {
		return nil, err
	}
	out := make(ListPlaces200JSONResponse, len(list))
	for i, p := range list {
		out[i] = Place{Id: p.ID, Parent: p.Parent, Name: p.Name, Rack: p.Rack, Height: p.Height, Path: p.Path}
	}
	return out, nil
}

func placeInput(f PlaceFields) inventory.PlaceInput {
	return inventory.PlaceInput{Parent: f.Parent, Name: f.Name, Rack: f.Rack, Height: value(f.Height)}
}

// AddPlace adds a place; only admins may.
func (s *Server) AddPlace(ctx context.Context, req AddPlaceRequestObject) (AddPlaceResponseObject, error) {
	if err := onlyAdmins(ctx, "define places"); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the place"))
	}
	id, err := s.Inventory.AddPlace(ctx, session(ctx).PersonID, placeInput(*req.Body))
	if err != nil {
		return nil, inventoryError(err)
	}
	return AddPlace201JSONResponse{Id: id}, nil
}

// EditPlace renames, moves or changes a place; only admins may.
func (s *Server) EditPlace(ctx context.Context, req EditPlaceRequestObject) (EditPlaceResponseObject, error) {
	if err := onlyAdmins(ctx, "define places"); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the place"))
	}
	if err := s.Inventory.EditPlace(ctx, session(ctx).PersonID, req.Place, placeInput(*req.Body)); err != nil {
		return nil, inventoryError(err)
	}
	return EditPlace204Response{}, nil
}

// RemovePlace removes a place that holds nothing; only admins may.
func (s *Server) RemovePlace(ctx context.Context, req RemovePlaceRequestObject) (RemovePlaceResponseObject, error) {
	if err := onlyAdmins(ctx, "define places"); err != nil {
		return nil, err
	}
	if err := s.Inventory.DeletePlace(ctx, session(ctx).PersonID, req.Place); err != nil {
		return nil, inventoryError(err)
	}
	return RemovePlace204Response{}, nil
}

func dateOut(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.DateOnly)
}

func assetOut(a inventory.Asset) Asset {
	return Asset{
		Id: a.ID, Tag: a.Tag, Name: a.Name, Kind: AssetKind(a.Kind), Maker: a.Maker, Model: a.Model,
		SerialNumber: a.SerialNumber, State: AssetState(a.State), Place: a.Place, PlacePath: a.PlacePath,
		RackUnit: a.RackUnit, RackUnits: a.RackUnits, Owner: a.Owner, Supplier: a.Supplier,
		PurchasedOn: dateOut(a.PurchasedOn), Price: a.Price, Currency: a.Currency, OrderReference: a.OrderReference,
		WarrantyEnds: dateOut(a.WarrantyEnds), WarrantyProvider: a.WarrantyProvider, Notes: a.Notes,
		Warranty: AssetWarranty(a.Warranty), Machine: optionalID(a.Machine), MachineName: optionalText(a.MachineName),
	}
}

func optionalText(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// parseDate reads a date such as 2026-03-31, empty for none.
func parseDate(what, text string) (time.Time, error) {
	if text == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.DateOnly, text)
	if err != nil {
		return time.Time{}, fail(http.StatusUnprocessableEntity, fmt.Errorf("%w: a %s is a date such as 2026-03-31", inventory.ErrInvalid, what))
	}
	return t, nil
}

// assetInput reads what an engineer entered of an asset.
func assetInput(f AssetFields) (inventory.AssetInput, error) {
	in := inventory.AssetInput{
		Tag: value(f.Tag), Name: f.Name, Kind: string(f.Kind), Maker: value(f.Maker), Model: value(f.Model),
		SerialNumber: value(f.SerialNumber), State: string(value(f.State)), Place: value(f.Place),
		RackUnit: value(f.RackUnit), RackUnits: value(f.RackUnits), Owner: value(f.Owner), Supplier: value(f.Supplier),
		Price: value(f.Price), Currency: value(f.Currency), OrderReference: value(f.OrderReference),
		WarrantyProvider: value(f.WarrantyProvider), Notes: value(f.Notes),
	}
	var err error
	if in.PurchasedOn, err = parseDate("purchase date", value(f.PurchasedOn)); err != nil {
		return in, err
	}
	in.WarrantyEnds, err = parseDate("warranty end", value(f.WarrantyEnds))
	return in, err
}

// ListAssets lists the assets.
func (s *Server) ListAssets(ctx context.Context, req ListAssetsRequestObject) (ListAssetsResponseObject, error) {
	f := inventory.Filter{Kind: string(value(req.Params.Kind)), State: string(value(req.Params.State)), Place: value(req.Params.Place)}
	list, err := s.Inventory.Assets(ctx, f)
	if err != nil {
		return nil, err
	}
	out := make(ListAssets200JSONResponse, len(list))
	for i, a := range list {
		out[i] = assetOut(a)
	}
	return out, nil
}

// AddAsset adds an asset.
func (s *Server) AddAsset(ctx context.Context, req AddAssetRequestObject) (AddAssetResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the asset"))
	}
	in, err := assetInput(*req.Body)
	if err != nil {
		return nil, err
	}
	id, err := s.Inventory.AddAsset(ctx, session(ctx).PersonID, in)
	if err != nil {
		return nil, inventoryError(err)
	}
	return AddAsset201JSONResponse{Id: id}, nil
}

// GetAsset returns an asset with its edits.
func (s *Server) GetAsset(ctx context.Context, req GetAssetRequestObject) (GetAssetResponseObject, error) {
	a, err := s.Inventory.Asset(ctx, req.Asset)
	if err != nil {
		return nil, inventoryError(err)
	}
	edits, err := s.Inventory.Edits(ctx, req.Asset)
	if err != nil {
		return nil, err
	}
	out := GetAsset200JSONResponse{Asset: assetOut(a), Edits: make([]InventoryEdit, len(edits))}
	// Its machine's hardware: from its management interface, or else its
	// system.
	if a.Machine != 0 {
		m, err := s.Machines.Machine(ctx, a.Machine)
		if err != nil {
			return nil, err
		}
		out.Hardware = hardware(m.Hardware)
		if m.Management != nil && m.Management.Hardware != nil {
			out.Hardware = hardware(m.Management.Hardware)
		}
	}
	for i, e := range edits {
		out.Edits[i] = InventoryEdit{At: e.At, Who: e.Who, Part: e.Part, Before: e.Before, After: e.After}
	}
	return out, nil
}

// EditAsset changes what an asset holds.
func (s *Server) EditAsset(ctx context.Context, req EditAssetRequestObject) (EditAssetResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the asset"))
	}
	in, err := assetInput(*req.Body)
	if err != nil {
		return nil, err
	}
	if err := s.Inventory.EditAsset(ctx, session(ctx).PersonID, req.Asset, in); err != nil {
		return nil, inventoryError(err)
	}
	return EditAsset204Response{}, nil
}

// RemoveAsset deletes an asset entered by mistake.
func (s *Server) RemoveAsset(ctx context.Context, req RemoveAssetRequestObject) (RemoveAssetResponseObject, error) {
	if err := s.Inventory.DeleteAsset(ctx, session(ctx).PersonID, req.Asset); err != nil {
		return nil, inventoryError(err)
	}
	return RemoveAsset204Response{}, nil
}

// spreadsheet answers a spreadsheet to download, named name.
func spreadsheet(name string, data []byte) (io.Reader, int64, *string) {
	disposition := fmt.Sprintf(`attachment; filename="%s"`, name)
	return bytes.NewReader(data), int64(len(data)), &disposition
}

// GetAssetTemplate returns the empty spreadsheet of assets.
func (s *Server) GetAssetTemplate(_ context.Context, _ GetAssetTemplateRequestObject) (GetAssetTemplateResponseObject, error) {
	body, length, disposition := spreadsheet("lanvoy-assets.csv", inventory.Template())
	return GetAssetTemplate200TextcsvResponse{Body: body, ContentLength: length,
		Headers: GetAssetTemplate200ResponseHeaders{ContentDisposition: disposition}}, nil
}

// ExportAssets returns the assets the list shows as a spreadsheet.
func (s *Server) ExportAssets(ctx context.Context, req ExportAssetsRequestObject) (ExportAssetsResponseObject, error) {
	f := inventory.Filter{Kind: string(value(req.Params.Kind)), State: string(value(req.Params.State)), Place: value(req.Params.Place)}
	data, err := s.Inventory.Export(ctx, f)
	if err != nil {
		return nil, err
	}
	body, length, disposition := spreadsheet(fmt.Sprintf("lanvoy-assets-%s.csv", time.Now().Format(time.DateOnly)), data)
	return ExportAssets200TextcsvResponse{Body: body, ContentLength: length,
		Headers: ExportAssets200ResponseHeaders{ContentDisposition: disposition}}, nil
}

func importOut(imp inventory.Import) AssetImport {
	out := AssetImport{Rows: make([]AssetImportRow, len(imp.Rows)), Fingerprint: imp.Fingerprint, Written: imp.Written}
	for i, r := range imp.Rows {
		row := AssetImportRow{Line: r.Line, Status: AssetImportRowStatus(r.Status), Asset: optionalID(r.Asset), Name: r.Name,
			Changes: make([]AssetImportChange, len(r.Changes)), Reason: optionalText(r.Reason)}
		for j, c := range r.Changes {
			row.Changes[j] = AssetImportChange{Field: c.Field, Before: c.Before, After: c.After}
		}
		out.Rows[i] = row
	}
	return out
}

// ImportAssets previews an import of assets from a spreadsheet, or writes
// the one previewed.
func (s *Server) ImportAssets(ctx context.Context, req ImportAssetsRequestObject) (ImportAssetsResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the spreadsheet"))
	}
	imp, err := s.Inventory.Import(ctx, session(ctx).PersonID, req.Body.Spreadsheet, value(req.Body.Fingerprint))
	switch {
	case errors.Is(err, inventory.ErrChanged):
		return ImportAssets409JSONResponse(importOut(imp)), nil
	case err != nil && !imp.Written:
		return nil, inventoryError(err)
	case err != nil:
		// Written, what follows, such as a flag, failing is no failure of
		// the import.
		slog.Error("after an import", "error", err)
	}
	return ImportAssets200JSONResponse(importOut(imp)), nil
}
