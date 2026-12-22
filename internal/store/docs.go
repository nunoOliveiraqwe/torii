package store

import (
	"github.com/go-openapi/spec"
	"github.com/nunoOliveiraqwe/torii/internal/domain"
)

type MiddlewareStore struct {
	DocsStore DocsStore
}

type DocsStore interface {
	SaveEndpoint(id uint, backend string, method string, path string, operation []byte)
	GetOperationForId(id uint) (spec.Operation, error)
	GetEndpointByMethodAndPath(backend, method string) ([]domain.EndpointPath, error)
	GetAllOperationsForBackend(backend string) ([]domain.Endpoint, error)
}
