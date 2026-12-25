package httpapi

import (
	"context"

	"github.com/coxess/forgecloud/internal/gen/apiv1"
	"github.com/coxess/forgecloud/internal/server/domains"
)

// ListDomains implements apiv1.StrictServerInterface.
func (h *handlers) ListDomains(ctx context.Context, req apiv1.ListDomainsRequestObject) (apiv1.ListDomainsResponseObject, error) {
	found, err := h.api.domains.List(ctx, principal(ctx), req.ApplicationId)
	if err != nil {
		return nil, err
	}
	list := apiv1.DomainList{Items: make([]apiv1.Domain, len(found))}
	for i, d := range found {
		list.Items[i] = domainDTO(d)
	}
	return apiv1.ListDomains200JSONResponse(list), nil
}

// CreateDomain implements apiv1.StrictServerInterface.
func (h *handlers) CreateDomain(ctx context.Context, req apiv1.CreateDomainRequestObject) (apiv1.CreateDomainResponseObject, error) {
	if req.Body == nil {
		return nil, errNoBody
	}
	d, err := h.api.domains.Create(ctx, principal(ctx), req.ApplicationId, req.Body.Hostname)
	if err != nil {
		return nil, err
	}
	return apiv1.CreateDomain201JSONResponse(domainDTO(d)), nil
}

// DeleteDomain implements apiv1.StrictServerInterface.
func (h *handlers) DeleteDomain(ctx context.Context, req apiv1.DeleteDomainRequestObject) (apiv1.DeleteDomainResponseObject, error) {
	if err := h.api.domains.Delete(ctx, principal(ctx), req.DomainId); err != nil {
		return nil, err
	}
	return apiv1.DeleteDomain204Response{}, nil
}

// CheckDomain implements apiv1.StrictServerInterface.
func (h *handlers) CheckDomain(ctx context.Context, req apiv1.CheckDomainRequestObject) (apiv1.CheckDomainResponseObject, error) {
	d, err := h.api.domains.Check(ctx, principal(ctx), req.DomainId)
	if err != nil {
		return nil, err
	}
	return apiv1.CheckDomain200JSONResponse(domainDTO(d)), nil
}

func domainDTO(d domains.Domain) apiv1.Domain {
	dto := apiv1.Domain{
		Id: d.ID, Hostname: d.Hostname, Status: apiv1.DomainStatus(d.Status), LastError: d.LastError,
		ExpectedRecords: []apiv1.DnsRecord{},
	}
	if a := address(d.PublicIPv4); a != nil {
		dto.ExpectedRecords = append(dto.ExpectedRecords, apiv1.DnsRecord{Type: "A", Value: *a})
	}
	if a := address(d.PublicIPv6); a != nil {
		dto.ExpectedRecords = append(dto.ExpectedRecords, apiv1.DnsRecord{Type: "AAAA", Value: *a})
	}
	return dto
}
