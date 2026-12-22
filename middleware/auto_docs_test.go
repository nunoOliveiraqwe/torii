package middleware

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/go-openapi/spec"
	"github.com/nunoOliveiraqwe/torii/internal/domain"
	"github.com/nunoOliveiraqwe/torii/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeEndpoint struct {
	id        uint
	backend   string
	method    string
	path      string
	operation []byte
}

type fakeDocsStore struct {
	endpoints []*fakeEndpoint
	nextId    uint
}

var _ store.DocsStore = (*fakeDocsStore)(nil)

func (f *fakeDocsStore) SaveEndpoint(id uint, backend, method, path string, operation []byte) {
	backend = strings.ToLower(backend)
	method = strings.ToLower(method)

	if id != 0 {
		for _, endpoint := range f.endpoints {
			if endpoint.id == id {
				endpoint.path = path
				endpoint.operation = append([]byte(nil), operation...)
				return
			}
		}
		return
	}

	for _, endpoint := range f.endpoints {
		if endpoint.backend == backend && endpoint.method == method && endpoint.path == path {
			endpoint.operation = append([]byte(nil), operation...)
			return
		}
	}

	f.nextId++
	f.endpoints = append(f.endpoints, &fakeEndpoint{
		id:        f.nextId,
		backend:   backend,
		method:    method,
		path:      path,
		operation: append([]byte(nil), operation...),
	})
}

func (f *fakeDocsStore) GetOperationForId(id uint) (spec.Operation, error) {
	for _, endpoint := range f.endpoints {
		if endpoint.id != id {
			continue
		}

		var operation spec.Operation
		if err := json.Unmarshal(endpoint.operation, &operation); err != nil {
			return spec.Operation{}, err
		}
		return operation, nil
	}
	return spec.Operation{}, fmt.Errorf("endpoint %d not found", id)
}

func (f *fakeDocsStore) GetEndpointByMethodAndPath(backend, method string) ([]domain.EndpointPath, error) {
	paths := make([]domain.EndpointPath, 0)
	for _, endpoint := range f.endpoints {
		if strings.EqualFold(endpoint.backend, backend) && strings.EqualFold(endpoint.method, method) {
			paths = append(paths, domain.EndpointPath{Id: endpoint.id, Path: endpoint.path})
		}
	}
	return paths, nil
}

func (f *fakeDocsStore) GetAllOperationsForBackend(backend string) ([]domain.Endpoint, error) {
	endpoints := make([]domain.Endpoint, 0)
	for _, endpoint := range f.endpoints {
		if !strings.EqualFold(endpoint.backend, backend) {
			continue
		}

		var operation spec.Operation
		if err := json.Unmarshal(endpoint.operation, &operation); err != nil {
			return nil, err
		}
		endpoints = append(endpoints, domain.Endpoint{
			Path:   endpoint.path,
			Method: endpoint.method,
			Op:     operation,
		})
	}
	return endpoints, nil
}

func (f *fakeDocsStore) pathsFor(method string) []string {
	paths, _ := f.GetEndpointByMethodAndPath("example.test", method)
	result := make([]string, 0, len(paths))
	for _, path := range paths {
		result = append(result, path.Path)
	}
	return result
}

func (f *fakeDocsStore) operationFor(method, path string) (spec.Operation, bool) {
	endpoints, _ := f.GetAllOperationsForBackend("example.test")
	for _, endpoint := range endpoints {
		if strings.EqualFold(endpoint.Method, method) && endpoint.Path == path {
			return endpoint.Op, true
		}
	}
	return spec.Operation{}, false
}

func recordDoc(t *testing.T, docs *fakeDocsStore, method, rawPath string, requestBody, responseBody interface{}, statusCode int, requestContentType, responseContentType string) {
	t.Helper()

	parsed, err := url.Parse(rawPath)
	require.NoError(t, err)

	requestHeaders := make(http.Header)
	if requestContentType != "" {
		requestHeaders.Set(contentType, requestContentType)
	}
	responseHeaders := make(http.Header)
	if responseContentType != "" {
		responseHeaders.Set(contentType, responseContentType)
	}

	storeEndpointDocumentation(docs, "example.test", endpointDocumentation{
		URL:             parsed,
		Method:          method,
		RequestBody:     requestBody,
		ResponseBody:    responseBody,
		StatusCode:      statusCode,
		RequestHeaders:  requestHeaders,
		ResponseHeaders: responseHeaders,
	})
}

func recordJSONDoc(t *testing.T, docs *fakeDocsStore, method, rawPath, requestJSON, responseJSON string, statusCode int) {
	t.Helper()

	requestBody, requestContentType := jsonBody(t, requestJSON)
	responseBody, responseContentType := jsonBody(t, responseJSON)
	recordDoc(t, docs, method, rawPath, requestBody, responseBody, statusCode, requestContentType, responseContentType)
}

func jsonBody(t *testing.T, raw string) (interface{}, string) {
	t.Helper()
	if raw == "" {
		return nil, ""
	}

	var value interface{}
	require.NoError(t, json.Unmarshal([]byte(raw), &value))
	return value, jsonType
}

func TestAutoDocsSeparatesDifferentResponseShapes(t *testing.T) {
	docs := &fakeDocsStore{}

	recordJSONDoc(t, docs, http.MethodGet, "/api/health", "", `{"status":"ok","worker_alive":true,"queued":3}`, http.StatusOK)
	recordJSONDoc(t, docs, http.MethodGet, "/api/jobs", "", `[{"id":"job-1","status":"queued"}]`, http.StatusOK)
	recordJSONDoc(t, docs, http.MethodGet, "/api/health", "", `{"status":"ok","worker_alive":true,"queued":4}`, http.StatusOK)

	assert.ElementsMatch(t, []string{"/api/health", "/api/jobs"}, docs.pathsFor(http.MethodGet))
}

func TestAutoDocsGroupsParameterizedPathsWithCompatibleBodies(t *testing.T) {
	docs := &fakeDocsStore{}

	recordJSONDoc(t, docs, http.MethodGet, "/api/jobs/job-1", "", `{"id":"job-1","status":"queued"}`, http.StatusOK)
	recordJSONDoc(t, docs, http.MethodGet, "/api/jobs/job-2", "", `{"id":"job-2","status":"queued"}`, http.StatusOK)
	recordJSONDoc(t, docs, http.MethodGet, "/api/jobs/job-3", "", `{"id":"job-3","status":"queued"}`, http.StatusOK)

	assert.Equal(t, []string{"/api/jobs/{a}"}, docs.pathsFor(http.MethodGet))

	operation, found := docs.operationFor(http.MethodGet, "/api/jobs/{a}")
	require.True(t, found)

	var pathParameterFound bool
	for _, parameter := range operation.Parameters {
		if parameter.Name == "a" && parameter.In == "path" {
			pathParameterFound = true
		}
	}
	assert.True(t, pathParameterFound)
}

func TestAutoDocsGroupsParameterizedPathsWithNullableFields(t *testing.T) {
	docs := &fakeDocsStore{}

	recordJSONDoc(t, docs, http.MethodGet, "/api/jobs/job-1", "",
		`{"id":"job-1","status":"completed","stage":"done","error":null,"output":{"audio_url":"/api/jobs/job-1/audio"},"finished_at":"2026-12-22T20:00:00Z"}`,
		http.StatusOK)
	recordJSONDoc(t, docs, http.MethodGet, "/api/jobs/job-2", "",
		`{"id":"job-2","status":"queued","stage":null,"error":null,"output":null,"finished_at":null}`,
		http.StatusOK)

	assert.Equal(t, []string{"/api/jobs/{a}"}, docs.pathsFor(http.MethodGet))
}

func TestAutoDocsSeparatesDifferentRequestBodies(t *testing.T) {
	docs := &fakeDocsStore{}

	recordJSONDoc(t, docs, http.MethodPost, "/api/actions/start", `{"command":"start"}`, `{"ok":true}`, http.StatusOK)
	recordJSONDoc(t, docs, http.MethodPost, "/api/actions/stop", `{"mode":"stop","force":true}`, `{"ok":true}`, http.StatusOK)

	assert.ElementsMatch(t, []string{"/api/actions/start", "/api/actions/stop"}, docs.pathsFor(http.MethodPost))
}

func TestAutoDocsExistingTemplateDoesNotAbsorbDifferentLiteralRoute(t *testing.T) {
	docs := &fakeDocsStore{}

	recordJSONDoc(t, docs, http.MethodGet, "/api/jobs/job-1", "", `{"id":"job-1","status":"queued"}`, http.StatusOK)
	recordJSONDoc(t, docs, http.MethodGet, "/api/jobs/job-2", "", `{"id":"job-2","status":"queued"}`, http.StatusOK)
	recordJSONDoc(t, docs, http.MethodGet, "/api/orders/order-1", "", `{"id":"order-1","status":"open"}`, http.StatusOK)
	recordJSONDoc(t, docs, http.MethodGet, "/api/orders/order-2", "", `{"id":"order-2","status":"open"}`, http.StatusOK)

	assert.ElementsMatch(t, []string{"/api/jobs/{a}", "/api/orders/{a}"}, docs.pathsFor(http.MethodGet))
}

func TestAutoDocsSeparatesBodylessRepliesByMediaType(t *testing.T) {
	docs := &fakeDocsStore{}

	recordDoc(t, docs, http.MethodGet, "/api/stream", nil, nil, http.StatusOK, "", "audio/mpeg")
	recordDoc(t, docs, http.MethodGet, "/api/events", nil, nil, http.StatusOK, "", "text/event-stream")

	assert.ElementsMatch(t, []string{"/api/stream", "/api/events"}, docs.pathsFor(http.MethodGet))
}

func TestAutoDocsKeepsTemplateWhenNewStatusHasDifferentBody(t *testing.T) {
	docs := &fakeDocsStore{}

	recordJSONDoc(t, docs, http.MethodGet, "/api/jobs/job-1", "", `{"id":"job-1","status":"queued"}`, http.StatusOK)
	recordDoc(t, docs, http.MethodGet, "/api/jobs/job-2", nil, nil, http.StatusNotFound, "", "text/plain; charset=utf-8")

	assert.Equal(t, []string{"/api/jobs/{a}"}, docs.pathsFor(http.MethodGet))
}
