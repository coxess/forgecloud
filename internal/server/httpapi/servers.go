package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/netip"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/gen/apiv1"
	"github.com/coxess/forgecloud/internal/server/apperr"
	"github.com/coxess/forgecloud/internal/server/servers"
	"github.com/coxess/forgecloud/internal/server/telemetry"
)

const defaultLimit = 50

// handlers implements the generated strict server with the services.
type handlers struct{ api *api }

var _ apiv1.StrictServerInterface = (*handlers)(nil)

// ListServers implements apiv1.StrictServerInterface.
func (h *handlers) ListServers(ctx context.Context, req apiv1.ListServersRequestObject) (apiv1.ListServersResponseObject, error) {
	limit := defaultLimit
	if req.Params.Limit != nil {
		limit = *req.Params.Limit
	}
	before := uuid.Nil
	if req.Params.Cursor != nil {
		var err error
		if before, err = decodeCursor(*req.Params.Cursor); err != nil {
			return nil, err
		}
	}
	views, more, err := h.api.servers.List(ctx, principal(ctx), limit, before)
	if err != nil {
		return nil, err
	}
	list := apiv1.ServerList{Items: make([]apiv1.Server, len(views))}
	for i, view := range views {
		list.Items[i] = serverDTO(view)
	}
	if more && len(views) > 0 {
		next := encodeCursor(views[len(views)-1].ID)
		list.NextCursor = &next
	}
	return apiv1.ListServers200JSONResponse(list), nil
}

// CreateServer implements apiv1.StrictServerInterface.
func (h *handlers) CreateServer(ctx context.Context, req apiv1.CreateServerRequestObject) (apiv1.CreateServerResponseObject, error) {
	if req.Body == nil {
		return nil, apperr.New(apperr.MalformedRequest, "A request body is required.")
	}
	view, install, err := h.api.servers.Create(ctx, principal(ctx), servers.NewServer{
		Name:       req.Body.Name,
		PublicIPv4: req.Body.PublicIpv4,
		PublicIPv6: req.Body.PublicIpv6,
	})
	if err != nil {
		return nil, err
	}
	return apiv1.CreateServer201JSONResponse{Server: serverDTO(view), Enrollment: enrollmentDTO(install)}, nil
}

// GetServer implements apiv1.StrictServerInterface.
func (h *handlers) GetServer(ctx context.Context, req apiv1.GetServerRequestObject) (apiv1.GetServerResponseObject, error) {
	view, err := h.api.servers.Get(ctx, principal(ctx), req.ServerId)
	if err != nil {
		return nil, err
	}
	return apiv1.GetServer200JSONResponse(serverDTO(view)), nil
}

// UpdateServer implements apiv1.StrictServerInterface.
func (h *handlers) UpdateServer(ctx context.Context, req apiv1.UpdateServerRequestObject) (apiv1.UpdateServerResponseObject, error) {
	fields, ok := ctx.Value(patchKey{}).(map[string]any)
	if !ok || req.Body == nil {
		return nil, apperr.New(apperr.MalformedRequest, "A request body is required.")
	}
	optional := func(name string, value *string) servers.Optional {
		_, set := fields[name]
		return servers.Optional{Set: set, Value: value}
	}
	view, err := h.api.servers.Update(ctx, principal(ctx), req.ServerId, servers.Patch{
		Name:       req.Body.Name,
		PublicIPv4: optional("public_ipv4", req.Body.PublicIpv4),
		PublicIPv6: optional("public_ipv6", req.Body.PublicIpv6),
	})
	if err != nil {
		return nil, err
	}
	return apiv1.UpdateServer200JSONResponse(serverDTO(view)), nil
}

// DeleteServer implements apiv1.StrictServerInterface.
func (h *handlers) DeleteServer(ctx context.Context, req apiv1.DeleteServerRequestObject) (apiv1.DeleteServerResponseObject, error) {
	if err := h.api.servers.Delete(ctx, principal(ctx), req.ServerId); err != nil {
		return nil, err
	}
	return apiv1.DeleteServer204Response{}, nil
}

// CreateEnrollmentToken implements apiv1.StrictServerInterface.
func (h *handlers) CreateEnrollmentToken(ctx context.Context, req apiv1.CreateEnrollmentTokenRequestObject) (apiv1.CreateEnrollmentTokenResponseObject, error) {
	install, err := h.api.servers.CreateEnrollment(ctx, principal(ctx), req.ServerId)
	if err != nil {
		return nil, err
	}
	return apiv1.CreateEnrollmentToken201JSONResponse(enrollmentDTO(install)), nil
}

// RevokeServer implements apiv1.StrictServerInterface.
func (h *handlers) RevokeServer(ctx context.Context, req apiv1.RevokeServerRequestObject) (apiv1.RevokeServerResponseObject, error) {
	view, err := h.api.servers.Revoke(ctx, principal(ctx), req.ServerId)
	if err != nil {
		return nil, err
	}
	return apiv1.RevokeServer200JSONResponse(serverDTO(view)), nil
}

// GetServerMetrics implements apiv1.StrictServerInterface.
func (h *handlers) GetServerMetrics(ctx context.Context, req apiv1.GetServerMetricsRequestObject) (apiv1.GetServerMetricsResponseObject, error) {
	step := time.Duration(0)
	if req.Params.Step != nil {
		step = time.Duration(*req.Params.Step) * time.Second
	}
	samples, err := h.api.servers.Metrics(ctx, principal(ctx), req.ServerId, req.Params.From, req.Params.To, step)
	if err != nil {
		return nil, err
	}
	list := apiv1.ServerMetricList{Items: make([]apiv1.ServerMetrics, len(samples))}
	for i, s := range samples {
		list.Items[i] = metricsDTO(s)
	}
	return apiv1.GetServerMetrics200JSONResponse(list), nil
}

// GetOverview implements apiv1.StrictServerInterface.
func (h *handlers) GetOverview(ctx context.Context, _ apiv1.GetOverviewRequestObject) (apiv1.GetOverviewResponseObject, error) {
	counts, err := h.api.servers.Overview(ctx, principal(ctx))
	if err != nil {
		return nil, err
	}
	var overview apiv1.Overview
	overview.Servers.Total = counts.Total
	overview.Servers.Online = counts.Online
	overview.Servers.Offline = counts.Offline
	overview.Servers.Pending = counts.Pending
	overview.Servers.Revoked = counts.Revoked
	return apiv1.GetOverview200JSONResponse(overview), nil
}

func serverDTO(v servers.View) apiv1.Server {
	s := apiv1.Server{
		Id:            v.ID,
		Name:          v.Name,
		Status:        apiv1.ServerStatus(v.Status),
		PublicIpv4:    address(v.PublicIPv4),
		PublicIpv6:    address(v.PublicIPv6),
		AgentOutdated: v.AgentOutdated,
		RoutesInSync:  v.RoutesInSync,
		CreatedAt:     v.CreatedAt.UTC(),
	}
	if v.AgentVersion != "" {
		s.AgentVersion = &v.AgentVersion
	}
	if v.LastSeenAt != nil {
		seen := v.LastSeenAt.UTC()
		s.LastSeenAt = &seen
	}
	if v.Metrics != nil {
		m := metricsDTO(*v.Metrics)
		s.Metrics = &m
	}
	return s
}

func address(a netip.Addr) *string {
	if !a.IsValid() {
		return nil
	}
	s := a.String()
	return &s
}

func metricsDTO(s telemetry.Sample) apiv1.ServerMetrics {
	return apiv1.ServerMetrics{
		SampledAt:        s.SampledAt.UTC(),
		CpuPercent:       s.CPUPercent,
		MemoryUsedBytes:  s.MemoryUsedBytes,
		MemoryTotalBytes: s.MemoryTotalBytes,
		DiskUsedBytes:    s.DiskUsedBytes,
		DiskTotalBytes:   s.DiskTotalBytes,
	}
}

func enrollmentDTO(i servers.Install) apiv1.Enrollment {
	return apiv1.Enrollment{Command: i.Command, Token: i.Token.Expose(), ExpiresAt: i.ExpiresAt.UTC()}
}

// cursor is the position after the last item of a page. Clients treat it as
// opaque.
type cursor struct {
	ID uuid.UUID `json:"id"`
}

func encodeCursor(id uuid.UUID) string {
	data, _ := json.Marshal(cursor{ID: id})
	return base64.RawURLEncoding.EncodeToString(data)
}

func decodeCursor(s string) (uuid.UUID, error) {
	invalid := apperr.New(apperr.InvalidCursor, "The cursor is not valid.")
	data, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return uuid.Nil, invalid
	}
	var c cursor
	if err := json.Unmarshal(data, &c); err != nil || c.ID == uuid.Nil {
		return uuid.Nil, invalid
	}
	return c.ID, nil
}
