package domain

import "github.com/go-openapi/spec"

type EndpointPath struct {
	Id   uint
	Path string
}

type Endpoint struct {
	Path   string
	Method string
	Op     spec.Operation
}
