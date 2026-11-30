package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"

	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
)

// ListSticks returns the USB sticks still waiting.
func (s *Server) ListSticks(ctx context.Context, _ ListSticksRequestObject) (ListSticksResponseObject, error) {
	list, err := s.Machines.Sticks(ctx)
	if err != nil {
		return nil, err
	}
	out := make(ListSticks200JSONResponse, len(list))
	for i, k := range list {
		out[i] = *stick(&k)
	}
	return out, nil
}

// MakeStick makes a USB stick for the person asking.
func (s *Server) MakeStick(ctx context.Context, req MakeStickRequestObject) (MakeStickResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the subnet"))
	}
	k, err := s.Machines.MakeStick(ctx, session(ctx).PersonID, req.Body.Subnet)
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err)
	}
	if k, err = s.Machines.Stick(ctx, k.ID); err != nil {
		return nil, err
	}
	return MakeStick201JSONResponse(*stick(&k)), nil
}

// DownloadStick sends a USB stick's image to the person who made it.
func (s *Server) DownloadStick(ctx context.Context, req DownloadStickRequestObject) (DownloadStickResponseObject, error) {
	path, remove, err := s.Machines.StickImage(ctx, session(ctx).PersonID, req.Stick)
	switch {
	case errors.Is(err, machines.ErrNoStick):
		return nil, fail(http.StatusNotFound, err)
	case errors.Is(err, machines.ErrNotYourStick):
		return nil, fail(http.StatusForbidden, err)
	case err != nil:
		return nil, fail(http.StatusUnprocessableEntity, err)
	}
	f, err := os.Open(path) //nolint:gosec // The service's own file.
	if err != nil {
		remove()
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		remove()
		return nil, err
	}
	disposition := fmt.Sprintf(`attachment; filename="lanvoy-stick-%d.img"`, req.Stick)
	return DownloadStick200ApplicationoctetStreamResponse{
		Body: &sentFile{File: f, remove: remove}, ContentLength: info.Size(),
		Headers: DownloadStick200ResponseHeaders{ContentDisposition: &disposition},
	}, nil
}

// sentFile is a file the response removes once sent.
type sentFile struct {
	*os.File
	remove func()
}

func (f *sentFile) Close() error {
	err := f.File.Close()
	f.remove()
	return err
}

func stick(k *machines.Stick) *Stick {
	if k == nil {
		return nil
	}
	out := &Stick{
		Id: k.ID, MadeBy: k.MadeBy, MadeByName: k.MadeByName, MadeAt: k.MadeAt, ExpiresAt: k.ExpiresAt,
		Subnet: k.Subnet, Address: k.Address.String(), StartedAt: optionalTime(k.StartedAt),
	}
	if k.Machine != 0 {
		out.Machine, out.MachineName = &k.Machine, &k.MachineName
	}
	return out
}
