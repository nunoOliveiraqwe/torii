package middleware

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"strings"

	"github.com/go-openapi/spec"
	"github.com/nunoOliveiraqwe/torii/internal/domain"
	"github.com/nunoOliveiraqwe/torii/internal/store"
	"go.uber.org/zap"
)

const pathSeparator = "/"
const defaultMountingPath = "/docs"

const contentType = "Content-Type"
const jsonType = "application/json"

type AutoDocsConfig struct {
	mountPath string
}

func AutoDocsMiddleware(ctx BuildContext, next http.HandlerFunc, conf Config) http.HandlerFunc {
	var middlewareConfig = AutoDocsConfig{mountPath: defaultMountingPath}

	middlewareConfig.mountPath = conf.Options["mounting-path"].(string)

	hostname := ctx.Host

	docsStore := ctx.MiddlewareStore.DocsStore

	return func(writer http.ResponseWriter, request *http.Request) {

		// Serve swagger.json when accessing the mount path
		if strings.EqualFold(request.URL.Path, middlewareConfig.mountPath) {
			writer.Header().Set(contentType, jsonType)
			writer.WriteHeader(http.StatusOK)
			swaggerDoc := buildSwaggerDocument(docsStore, hostname, conf)
			err := json.NewEncoder(writer).Encode(swaggerDoc)
			if err != nil {
				zap.S().Error("Error encoding swagger: %v", err)
			}
			return
		}

		// Capture request body if it exists (any method could have a body)
		var requestBody interface{}
		if strings.Contains(request.Header.Get(contentType), jsonType) {
			if request.Body != nil {
				bodyBytes, err := io.ReadAll(request.Body)
				if err == nil {
					// Restore the request body so it can be read by the next handler
					request.Body = io.NopCloser(bytes.NewBuffer(bodyBytes))

					// Try to parse as JSON if Content-Type indicates JSON
					if len(bodyBytes) > 0 {
						json.Unmarshal(bodyBytes, &requestBody)
					}
				}
			}
		}

		// Create a response recorder to capture the response
		recorder := &responseRecorder{
			ResponseWriter: writer,
			body:           bytes.NewBufferString(""),
			statusCode:     http.StatusOK,
		}

		// Process the request
		next(recorder, request)

		// Check if the response is JSON (regardless of status code)
		responseContentType := recorder.Header().Get(contentType)
		var responseBody interface{}

		if strings.Contains(responseContentType, jsonType) && recorder.body.Len() > 0 {
			json.Unmarshal(recorder.body.Bytes(), &responseBody)
		}

		// Store endpoint documentation (always store, even if no JSON bodies)
		endpointDoc := endpointDocumentation{
			URL:             request.URL,
			Method:          request.Method,
			RequestBody:     requestBody,
			ResponseBody:    responseBody,
			StatusCode:      recorder.statusCode,
			RequestHeaders:  request.Header,
			ResponseHeaders: recorder.Header(),
		}

		go storeEndpointDocumentation(docsStore, hostname, endpointDoc)

		writer.WriteHeader(recorder.statusCode)
	}
}

func buildSwaggerDocument(store store.DocsStore, backend string, conf Config) spec.Swagger {

	endpoints, err := store.GetAllOperationsForBackend(backend)
	if err != nil {
		zap.S().Errorf("Error getting resources from database for backend: %v. Error:%v", backend, err)
	}

	swagger := spec.Swagger{
		SwaggerProps: spec.SwaggerProps{
			Swagger: "2.0",
			Host:    backend,
			Info: &spec.Info{
				InfoProps: spec.InfoProps{
					Title:   "torii docs generator",
					Version: "0.0.1",
				},
			},
			Paths: &spec.Paths{
				Paths: make(map[string]spec.PathItem),
			},
		},
	}

	var pathByMethods = make(map[string][]domain.Endpoint)

	for _, endpoint := range endpoints {
		pathByMethods[endpoint.Path] = append(pathByMethods[endpoint.Path], endpoint)
	}

	for path, methods := range pathByMethods {
		var pathItem = spec.PathItemProps{}

		for _, method := range methods {
			switch m := method.Method; m {
			case "get":
				pathItem.Get = &method.Op
			case "post":
				pathItem.Post = &method.Op
			case "put":
				pathItem.Put = &method.Op
			case "delete":
				pathItem.Delete = &method.Op
			case "patch":
				pathItem.Patch = &method.Op
			case "options":
				pathItem.Options = &method.Op
			case "head":
				pathItem.Head = &method.Op
			}
		}

		swagger.Paths.Paths[path] = spec.PathItem{
			PathItemProps: pathItem,
		}
	}

	return swagger
}

// Updated responseRecorder (unchanged)
type responseRecorder struct {
	http.ResponseWriter
	body       *bytes.Buffer
	statusCode int
}

func (rr *responseRecorder) Header() http.Header {
	return rr.ResponseWriter.Header()
}

func (rr *responseRecorder) Write(b []byte) (int, error) {
	rr.body.Write(b)
	return rr.ResponseWriter.Write(b)
}

func (rr *responseRecorder) WriteHeader(statusCode int) {
	rr.statusCode = statusCode
	//rr.ResponseWriter.WriteHeader(statusCode)
}

// Updated data structures
type endpointDocumentation struct {
	URL             *url.URL
	Method          string
	RequestBody     interface{}
	ResponseBody    interface{}
	StatusCode      int
	RequestHeaders  http.Header
	ResponseHeaders http.Header
}

type pathMetadata struct {
	DatabaseId   uint
	OriginalPath string
	TemplatePath string
	Parameters   map[uint]string
}

type pathCandidate struct {
	id        uint
	path      string
	segments  []string
	operation spec.Operation
}

type pathMatch struct {
	candidate        pathCandidate
	templatePath     string
	parameters       map[uint]string
	matchingLiterals int
	newParameters    int
	bodyScore        float64
}

const bodySimilarityThreshold = 0.5

// parsePathMetadata finds the existing endpoint a request belongs to and
// derives its template path.
//
// Paths with the same segment count are not automatically the same endpoint.
// A differing segment is only promoted to a path parameter when both stored
// and current request/response shapes look compatible. Existing templates
// keep their literal segments fixed, so /api/users/{a} does not absorb
// /api/orders/{b}.
func parsePathMetadata(existing []pathCandidate, path string, doc endpointDocumentation) pathMetadata {
	actualSegments := splitPath(path)
	emptyParameters := map[uint]string{}

	// An exact URL is always the same endpoint. Do not let body variations
	// split a route that is already known by its literal path.
	for _, candidate := range existing {
		if len(candidate.segments) != len(actualSegments) || hasPathParameter(candidate.segments) {
			continue
		}
		if pathSegmentsEqual(candidate.segments, actualSegments) {
			return pathMetadata{
				DatabaseId:   candidate.id,
				OriginalPath: path,
				TemplatePath: candidate.path,
				Parameters:   emptyParameters,
			}
		}
	}

	currentRequestSchema := schemaForBody(doc.RequestBody)
	currentResponseSchema := schemaForBody(doc.ResponseBody)

	var best *pathMatch

	for _, candidate := range existing {
		if len(candidate.segments) != len(actualSegments) {
			continue
		}

		parameterNames, hasParameters := pathParameters(candidate.segments)
		literalCount := len(actualSegments) - len(parameterNames)

		if hasParameters {
			literalsMatch := true
			for i, segment := range candidate.segments {
				if _, isParameter := parameterNames[uint(i)]; isParameter {
					continue
				}
				if !strings.EqualFold(segment, actualSegments[i]) {
					literalsMatch = false
					break
				}
			}
			if !literalsMatch {
				continue
			}

			compatible, bodyScore := bodiesCompatible(&candidate.operation, doc, currentRequestSchema, currentResponseSchema)
			if !compatible {
				continue
			}

			match := pathMatch{
				candidate:        candidate,
				templatePath:     candidate.path,
				parameters:       parameterNames,
				matchingLiterals: literalCount,
				bodyScore:        bodyScore,
			}
			if best == nil || betterPathMatch(match, *best) {
				best = &match
			}
			continue
		}

		diffPositions := make([]int, 0)
		for i, segment := range candidate.segments {
			if !strings.EqualFold(segment, actualSegments[i]) {
				diffPositions = append(diffPositions, i)
			}
		}
		if len(diffPositions) == 0 {
			continue
		}

		compatible, bodyScore := bodiesCompatible(&candidate.operation, doc, currentRequestSchema, currentResponseSchema)
		if !compatible {
			continue
		}

		templateSegments := append([]string(nil), actualSegments...)
		parameters := make(map[uint]string, len(diffPositions))
		usedNames := make(map[string]bool, len(diffPositions))
		for _, position := range diffPositions {
			name := nextParameterName(usedNames)
			parameters[uint(position)] = name
			templateSegments[position] = "{" + name + "}"
		}
		templatePath := buildPath(templateSegments)

		if hasPathConflict(existing, candidate.id, templatePath) {
			continue
		}

		match := pathMatch{
			candidate:        candidate,
			templatePath:     templatePath,
			parameters:       parameters,
			matchingLiterals: len(actualSegments) - len(diffPositions),
			newParameters:    len(diffPositions),
			bodyScore:        bodyScore,
		}
		if best == nil || betterPathMatch(match, *best) {
			best = &match
		}
	}

	if best == nil {
		return pathMetadata{
			DatabaseId:   0,
			OriginalPath: path,
			TemplatePath: buildPath(actualSegments),
			Parameters:   emptyParameters,
		}
	}

	return pathMetadata{
		DatabaseId:   best.candidate.id,
		OriginalPath: path,
		TemplatePath: best.templatePath,
		Parameters:   best.parameters,
	}
}

func betterPathMatch(candidate, current pathMatch) bool {
	if candidate.matchingLiterals != current.matchingLiterals {
		return candidate.matchingLiterals > current.matchingLiterals
	}
	if candidate.newParameters != current.newParameters {
		return candidate.newParameters < current.newParameters
	}
	if candidate.bodyScore != current.bodyScore {
		return candidate.bodyScore > current.bodyScore
	}
	return candidate.candidate.id < current.candidate.id
}

// bodiesCompatible compares the stored and current request/response shapes.
// Only JSON bodies are recorded by the middleware, so an absent body is
// treated as no evidence unless the media types are clearly different.
func bodiesCompatible(operation *spec.Operation, doc endpointDocumentation, currentRequestSchema, currentResponseSchema *spec.Schema) (bool, float64) {
	lowestScore := 1.0
	haveScore := false

	existingRequestSchema := requestBodySchemaForOperation(operation)
	if (existingRequestSchema == nil) != (currentRequestSchema == nil) {
		return false, 0
	}

	if currentRequestSchema != nil {
		score := schemaSimilarity(currentRequestSchema, existingRequestSchema)
		if score < bodySimilarityThreshold {
			return false, score
		}
		if !haveScore || score < lowestScore {
			lowestScore = score
		}
		haveScore = true
	} else if !mediaTypesCompatible(doc.RequestHeaders.Get(contentType), operation.Consumes) {
		return false, 0
	}

	if response, ok := responseForStatus(operation, doc.StatusCode); ok {
		existingResponseSchema := response.Schema
		if (existingResponseSchema == nil) != (currentResponseSchema == nil) {
			return false, 0
		}

		if currentResponseSchema != nil {
			score := schemaSimilarity(currentResponseSchema, existingResponseSchema)
			if score < bodySimilarityThreshold {
				return false, score
			}
			if !haveScore || score < lowestScore {
				lowestScore = score
			}
			haveScore = true
		} else if !mediaTypesCompatible(doc.ResponseHeaders.Get(contentType), operation.Produces) {
			return false, 0
		}
	}

	if !haveScore {
		return true, 1
	}

	return true, lowestScore
}

func requestBodySchemaForOperation(operation *spec.Operation) *spec.Schema {
	if operation == nil {
		return nil
	}
	for _, parameter := range operation.Parameters {
		if parameter.In == "body" {
			return parameter.Schema
		}
	}
	return nil
}

func responseForStatus(operation *spec.Operation, statusCode int) (spec.Response, bool) {
	if operation == nil || operation.Responses == nil {
		return spec.Response{}, false
	}
	response, ok := operation.Responses.StatusCodeResponses[statusCode]
	return response, ok
}

func schemaForBody(body interface{}) *spec.Schema {
	if body == nil {
		return nil
	}
	return JSONToSwaggerSchema(body)
}

// schemaSimilarity returns a rough structural similarity between two recorded
// JSON schemas. Values are intentionally ignored; /users/1 and /users/2 have
// the same shape and should remain the same endpoint.
func schemaSimilarity(first, second *spec.Schema) float64 {
	if first == nil || second == nil {
		if first == nil && second == nil {
			return 1
		}
		return 0
	}

	firstType := schemaType(first)
	secondType := schemaType(second)
	if firstType == "" || secondType == "" {
		if firstType == "" && secondType == "" {
			return 1
		}
		return 0
	}

	if firstType != secondType {
		if (firstType == "integer" || firstType == "number") &&
			(secondType == "integer" || secondType == "number") {
			return 1
		}
		// A nullable field can be present as null in one sample and hold a
		// value in another. That is normal variation, not a different body.
		if firstType == "null" || secondType == "null" {
			return 0.5
		}
		return 0
	}

	switch firstType {
	case "object":
		return objectSchemaSimilarity(first, second)
	case "array":
		if first.Items == nil || second.Items == nil ||
			first.Items.Schema == nil || second.Items.Schema == nil {
			return 0.5
		}
		return schemaSimilarity(first.Items.Schema, second.Items.Schema)
	default:
		return 1
	}
}

func schemaType(schema *spec.Schema) string {
	if schema == nil {
		return ""
	}
	for _, value := range schema.Type {
		if value != "" {
			return value
		}
	}
	if len(schema.Properties) > 0 {
		return "object"
	}
	if schema.Items != nil {
		return "array"
	}
	return ""
}

func objectSchemaSimilarity(first, second *spec.Schema) float64 {
	if len(first.Properties) == 0 && len(second.Properties) == 0 {
		return 1
	}
	if len(first.Properties) == 0 || len(second.Properties) == 0 {
		return 0.5
	}

	union := make(map[string]struct{}, len(first.Properties)+len(second.Properties))
	for key := range first.Properties {
		union[key] = struct{}{}
	}
	for key := range second.Properties {
		union[key] = struct{}{}
	}

	total := 0.0
	for key := range union {
		firstProperty, firstExists := first.Properties[key]
		secondProperty, secondExists := second.Properties[key]
		if firstExists && secondExists {
			total += schemaSimilarity(&firstProperty, &secondProperty)
		}
	}

	// Dice-style score so a response with optional fields omitted is still
	// considered compatible with a richer sample of the same endpoint.
	return total / (float64(len(first.Properties)+len(second.Properties)) / 2)
}

func mediaTypesCompatible(current string, existing []string) bool {
	current = normalizeMediaType(current)
	if current == "" {
		return true
	}

	found := false
	for _, value := range existing {
		normalized := normalizeMediaType(value)
		if normalized == "" {
			continue
		}
		found = true
		if normalized == current {
			return true
		}
	}

	return !found
}

func normalizeMediaType(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if mediaType, _, err := mime.ParseMediaType(value); err == nil {
		return strings.ToLower(mediaType)
	}
	if index := strings.IndexByte(value, ';'); index >= 0 {
		value = value[:index]
	}
	return strings.ToLower(strings.TrimSpace(value))
}

func splitPath(path string) []string {
	return strings.Split(strings.Trim(path, pathSeparator), pathSeparator)
}

func buildPath(segments []string) string {
	return pathSeparator + strings.Join(segments, pathSeparator)
}

func pathSegmentsEqual(first, second []string) bool {
	if len(first) != len(second) {
		return false
	}
	for i := range first {
		if !strings.EqualFold(first[i], second[i]) {
			return false
		}
	}
	return true
}

func pathParameterName(segment string) (string, bool) {
	if len(segment) < 3 || segment[0] != '{' || segment[len(segment)-1] != '}' {
		return "", false
	}
	name := segment[1 : len(segment)-1]
	if name == "" {
		return "", false
	}
	return name, true
}

func pathParameters(segments []string) (map[uint]string, bool) {
	parameters := make(map[uint]string)
	for i, segment := range segments {
		if name, ok := pathParameterName(segment); ok {
			parameters[uint(i)] = name
		}
	}
	return parameters, len(parameters) > 0
}

func hasPathParameter(segments []string) bool {
	for _, segment := range segments {
		if _, ok := pathParameterName(segment); ok {
			return true
		}
	}
	return false
}

func hasPathConflict(existing []pathCandidate, ignoredId uint, templatePath string) bool {
	for _, candidate := range existing {
		if candidate.id != ignoredId && candidate.path == templatePath {
			return true
		}
	}
	return false
}

func nextParameterName(used map[string]bool) string {
	for i := 0; ; i++ {
		name := parameterName(i)
		if !used[name] {
			used[name] = true
			return name
		}
	}
}

func parameterName(index int) string {
	index++
	var name []byte
	for index > 0 {
		index--
		name = append([]byte{byte('a' + index%26)}, name...)
		index /= 26
	}
	return string(name)
}

func loadPathCandidates(docsStore store.DocsStore, paths []domain.EndpointPath, segmentCount int) []pathCandidate {
	candidates := make([]pathCandidate, 0, len(paths))
	for _, path := range paths {
		segments := splitPath(path.Path)
		if len(segments) != segmentCount {
			continue
		}
		operation, err := docsStore.GetOperationForId(path.Id)
		if err != nil {
			zap.S().Errorf("Error getting stored operation for id %d: %v", path.Id, err)
			continue
		}
		candidates = append(candidates, pathCandidate{
			id:        path.Id,
			path:      path.Path,
			segments:  segments,
			operation: operation,
		})
	}
	return candidates
}

func parseQueryParams(query url.Values) []spec.ParamProps {

	var result []spec.ParamProps

	for k, values := range query {
		if len(values) > 0 {

			var q = spec.ParamProps{
				Name:     k,
				In:       "query",
				Required: false,
			}

			result = append(result, q)
		}
	}

	return result
}

// Updated database storage to handle any body type
func storeEndpointDocumentation(store store.DocsStore, backend string, doc endpointDocumentation) {

	pathsFromDatabase, err := store.GetEndpointByMethodAndPath(backend, doc.Method)
	if err != nil {
		zap.S().Error("Error getting existing endpoints paths from database", err)
	}

	candidates := loadPathCandidates(store, pathsFromDatabase, len(splitPath(doc.URL.Path)))
	pathMetadata := parsePathMetadata(candidates, doc.URL.Path, doc)
	queryMetadata := parseQueryParams(doc.URL.Query())

	request := JSONToSwaggerSchema(doc.RequestBody)
	response := JSONToSwaggerSchema(doc.ResponseBody)

	var op = spec.Operation{
		VendorExtensible: spec.VendorExtensible{},
		OperationProps: spec.OperationProps{
			Parameters: make([]spec.Parameter, 0),
			Responses: &spec.Responses{
				ResponsesProps: spec.ResponsesProps{
					StatusCodeResponses: make(map[int]spec.Response),
				},
			},
		},
	}

	if doc.RequestHeaders.Get(contentType) != "" {
		op.Consumes = []string{doc.RequestHeaders.Get(contentType)}
	}

	if doc.ResponseHeaders.Get(contentType) != "" {
		op.Produces = []string{doc.ResponseHeaders.Get(contentType)}
	}

	// add path params
	for _, v := range pathMetadata.Parameters {
		op.Parameters = append(op.Parameters, spec.Parameter{
			SimpleSchema: spec.SimpleSchema{
				Type: "string",
			},
			ParamProps: spec.ParamProps{
				Name:     v,
				In:       "path",
				Required: true,
			},
		})
	}

	// add query params
	for _, queryParam := range queryMetadata {
		op.Parameters = append(op.Parameters, spec.Parameter{
			SimpleSchema: spec.SimpleSchema{
				Type: "string",
			},
			ParamProps: queryParam,
		})
	}

	// add body as reference
	if doc.RequestBody != nil {
		op.Parameters = append(op.Parameters, spec.Parameter{
			ParamProps: spec.ParamProps{
				Name:     "body",
				In:       "body",
				Required: true,
				Schema:   request,
			},
		})
	}

	if doc.ResponseBody != nil {
		// add response
		op.Responses.ResponsesProps.StatusCodeResponses[doc.StatusCode] = spec.Response{
			ResponseProps: spec.ResponseProps{
				Description: fmt.Sprintf("%d", doc.StatusCode),
				Schema:      response,
			},
		}
	} else {
		op.Responses.ResponsesProps.StatusCodeResponses[doc.StatusCode] = spec.Response{
			ResponseProps: spec.ResponseProps{
				Description: fmt.Sprintf("%d", doc.StatusCode),
			},
		}
	}

	if pathMetadata.DatabaseId != 0 {
		operationForId, err := store.GetOperationForId(pathMetadata.DatabaseId)
		if err != nil {
			zap.S().Errorf("Error getting stored operation: %v", err)
		} else {
			mergeOperation(&operationForId, &op)
			op = operationForId
		}
	}

	marshalJSON, err := op.MarshalJSON()
	if err != nil {
		zap.S().Error("Error while creating JSON representation of operation", err)
		return
	}

	store.SaveEndpoint(pathMetadata.DatabaseId, backend, doc.Method, pathMetadata.TemplatePath, marshalJSON)
}

// JSONToSwaggerSchema converts JSON to go-swagger spec.Schema
func JSONToSwaggerSchema(jsonData interface{}) *spec.Schema {
	if jsonData == nil {
		return &spec.Schema{
			SchemaProps: spec.SchemaProps{
				Type: []string{"null"},
			},
		}
	}

	return mapValueToSwaggerSchema(reflect.ValueOf(jsonData))
}

// mapValueToSwaggerSchema recursively converts reflect.Value to spec.Schema
func mapValueToSwaggerSchema(v reflect.Value) *spec.Schema {
	// Handle nil values
	if !v.IsValid() {
		return &spec.Schema{
			SchemaProps: spec.SchemaProps{
				Type: []string{"null"},
			},
		}
	}

	// Handle interface types by getting the actual value
	if v.Kind() == reflect.Interface {
		if v.IsNil() {
			return &spec.Schema{
				SchemaProps: spec.SchemaProps{
					Type: []string{"null"},
				},
			}
		}
		v = v.Elem()
	}

	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return &spec.Schema{
			SchemaProps: spec.SchemaProps{
				Type:   []string{"integer"},
				Format: "int64",
			},
		}

	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return &spec.Schema{
			SchemaProps: spec.SchemaProps{
				Type:   []string{"integer"},
				Format: "int64",
			},
		}

	case reflect.Float32, reflect.Float64:
		return &spec.Schema{
			SchemaProps: spec.SchemaProps{
				Type:   []string{"number"},
				Format: "float",
			},
		}

	case reflect.String:
		return &spec.Schema{
			SchemaProps: spec.SchemaProps{
				Type: []string{"string"},
			},
		}

	case reflect.Bool:
		return &spec.Schema{
			SchemaProps: spec.SchemaProps{
				Type: []string{"boolean"},
			},
		}

	case reflect.Slice, reflect.Array:
		schema := &spec.Schema{
			SchemaProps: spec.SchemaProps{
				Type: []string{"array"},
			},
		}

		if v.Len() > 0 {
			// Get schema for the first element (assuming homogeneous array)
			items := mapValueToSwaggerSchema(v.Index(0))
			schema.Items = &spec.SchemaOrArray{
				Schema: items,
			}
		} else {
			// Empty array - default to string
			schema.Items = &spec.SchemaOrArray{
				Schema: &spec.Schema{
					SchemaProps: spec.SchemaProps{
						Type: []string{"string"},
					},
				},
			}
		}

		return schema

	case reflect.Map:
		schema := &spec.Schema{
			SchemaProps: spec.SchemaProps{
				Type:       []string{"object"},
				Properties: make(map[string]spec.Schema),
				Required:   []string{},
			},
		}

		// Iterate through map keys
		iter := v.MapRange()
		for iter.Next() {
			key := iter.Key().String()
			value := iter.Value()
			schema.Properties[key] = *mapValueToSwaggerSchema(value)

			// Add to required if not null
			if schema.Properties[key].Type[0] != "null" {
				schema.Required = append(schema.Required, key)
			}
		}

		return schema

	case reflect.Struct:
		schema := &spec.Schema{
			SchemaProps: spec.SchemaProps{
				Type:       []string{"object"},
				Properties: make(map[string]spec.Schema),
			},
		}

		t := v.Type()
		for i := 0; i < v.NumField(); i++ {
			field := v.Field(i)
			fieldType := t.Field(i)

			// Get JSON tag name
			jsonTag := fieldType.Tag.Get("json")
			fieldName := fieldType.Name
			if jsonTag != "" && jsonTag != "-" {
				parts := strings.Split(jsonTag, ",")
				if parts[0] != "" {
					fieldName = parts[0]
				}
			}

			schema.Properties[fieldName] = *mapValueToSwaggerSchema(field)
		}

		return schema

	default:
		return &spec.Schema{
			SchemaProps: spec.SchemaProps{
				Type:    []string{"string"},
				Default: fmt.Sprintf("%v", v.Interface()),
			},
		}
	}
}

// Detect common string formats
func detectAndSetFormats(schema *spec.Schema) {
	if schema.Type == nil || len(schema.Type) == 0 {
		return
	}

	if schema.Type[0] != "object" {
		detectFormatForStringSchema(schema)
		return
	}

	// Recursively process object properties
	for key, prop := range schema.Properties {
		detectFormatForStringSchema(&prop)
		schema.Properties[key] = prop

		// Handle nested objects
		if prop.Type != nil && len(prop.Type) > 0 && prop.Type[0] == "object" {
			detectAndSetFormats(&prop)
			schema.Properties[key] = prop
		}

		// Handle arrays
		if prop.Type != nil && len(prop.Type) > 0 && prop.Type[0] == "array" && prop.Items != nil && prop.Items.Schema != nil {
			if prop.Items.Schema.Type != nil && len(prop.Items.Schema.Type) > 0 {
				if prop.Items.Schema.Type[0] == "object" {
					detectAndSetFormats(prop.Items.Schema)
				} else if prop.Items.Schema.Type[0] == "string" {
					detectFormatForStringSchema(prop.Items.Schema)
				}
			}
		}
	}
}

func detectFormatForStringSchema(schema *spec.Schema) {
	if schema.Type == nil || len(schema.Type) == 0 || schema.Type[0] != "string" {
		return
	}

	if schema.Default == nil {
		return
	}

	str, ok := schema.Default.(string)
	if !ok {
		return
	}

	// Detect common formats
	switch {
	case isEmail(str):
		schema.Format = "email"
	case isUUID(str):
		schema.Format = "uuid"
	case isDateTime(str):
		schema.Format = "date-time"
	case isDate(str):
		schema.Format = "date"
	case isTime(str):
		schema.Format = "time"
	case isURI(str):
		schema.Format = "uri"
	case isHostname(str):
		schema.Format = "hostname"
	case isIPv4(str):
		schema.Format = "ipv4"
	case isIPv6(str):
		schema.Format = "ipv6"
	}
}

// Helper validation functions
func isEmail(s string) bool {
	return strings.Contains(s, "@") && strings.Contains(s, ".")
}

func isUUID(s string) bool {
	parts := strings.Split(s, "-")
	if len(parts) != 5 {
		return false
	}
	for _, part := range parts {
		if len(part) == 0 {
			return false
		}
	}
	return len(s) == 36
}

func isDateTime(s string) bool {
	return strings.Contains(s, "T") && (strings.HasSuffix(s, "Z") || strings.Contains(s, "+"))
}

func isDate(s string) bool {
	parts := strings.Split(s, "-")
	if len(parts) != 3 {
		return false
	}
	return len(parts[0]) == 4 && len(parts[1]) == 2 && len(parts[2]) == 2
}

func isTime(s string) bool {
	parts := strings.Split(s, ":")
	if len(parts) != 3 {
		return false
	}
	return len(parts[0]) == 2 && len(parts[1]) == 2 && len(parts[2]) == 2
}

func isURI(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") ||
		strings.HasPrefix(s, "ftp://") || strings.HasPrefix(s, "file://")
}

func isHostname(s string) bool {
	return !strings.Contains(s, "/") && !strings.Contains(s, ":") && strings.Contains(s, ".")
}

func isIPv4(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 4 {
		return false
	}
	for _, part := range parts {
		if len(part) == 0 || len(part) > 3 {
			return false
		}
		for _, c := range part {
			if c < '0' || c > '9' {
				return false
			}
		}
	}
	return true
}

func isIPv6(s string) bool {
	return strings.Contains(s, ":") && strings.Count(s, ":") >= 2
}

func mergeSchemas(target, source *spec.Schema) {
	if target.Type == nil || source.Type == nil {
		return
	}

	if len(target.Type) == 0 || len(source.Type) == 0 {
		return
	}

	if target.Type[0] != source.Type[0] {
		// Types conflict, use any type
		target.Type = []string{"object"}
		return
	}

	if target.Type[0] == "object" {
		for key, prop := range source.Properties {
			if existing, exists := target.Properties[key]; exists {
				mergeSchemas(&existing, &prop)
				target.Properties[key] = existing
			} else {
				target.Properties[key] = prop
			}
		}

		// Merge required fields
		requiredMap := make(map[string]bool)
		for _, req := range target.Required {
			requiredMap[req] = true
		}
		for _, req := range source.Required {
			if !requiredMap[req] {
				target.Required = append(target.Required, req)
			}
		}
	}

	if target.Type[0] == "array" && target.Items != nil && target.Items.Schema != nil &&
		source.Items != nil && source.Items.Schema != nil {
		mergeSchemas(target.Items.Schema, source.Items.Schema)
	}
}

// mergeOperation merges two spec.Operation objects, with the source operation
// taking precedence for conflicts
func mergeOperation(target, source *spec.Operation) {
	if target == nil || source == nil {
		return
	}

	// Merge basic properties
	if source.Description != "" {
		target.Description = source.Description
	}

	if source.Summary != "" {
		target.Summary = source.Summary
	}

	if source.ID != "" {
		target.ID = source.ID
	}

	if source.Deprecated {
		target.Deprecated = source.Deprecated
	}

	// Merge consumes (MIME types)
	target.Consumes = mergeStringSlices(target.Consumes, source.Consumes)

	// Merge produces (MIME types)
	target.Produces = mergeStringSlices(target.Produces, source.Produces)

	// Merge schemes
	target.Schemes = mergeStringSlices(target.Schemes, source.Schemes)

	// Merge tags
	target.Tags = mergeStringSlices(target.Tags, source.Tags)

	// Merge parameters
	target.Parameters = mergeParameters(target.Parameters, source.Parameters)

	// Merge responses
	if target.Responses == nil {
		target.Responses = &spec.Responses{}
	}
	if source.Responses != nil {
		mergeResponses(target.Responses, source.Responses)
	}

	// Merge security requirements
	target.Security = mergeSecurityRequirements(target.Security, source.Security)

	// Merge external docs
	if source.ExternalDocs != nil {
		if target.ExternalDocs == nil {
			target.ExternalDocs = &spec.ExternalDocumentation{}
		}
		if source.ExternalDocs.Description != "" {
			target.ExternalDocs.Description = source.ExternalDocs.Description
		}
		if source.ExternalDocs.URL != "" {
			target.ExternalDocs.URL = source.ExternalDocs.URL
		}
	}

	// Merge vendor extensions (x-* fields)
	mergeVendorExtensions(&target.VendorExtensible, &source.VendorExtensible)
}

// mergeStringSlices merges two string slices without duplicates
func mergeStringSlices(target, source []string) []string {
	if len(source) == 0 {
		return target
	}

	if len(target) == 0 {
		return source
	}

	seen := make(map[string]bool)
	result := make([]string, 0, len(target)+len(source))

	// Add target items
	for _, item := range target {
		if !seen[item] {
			seen[item] = true
			result = append(result, item)
		}
	}

	// Add source items
	for _, item := range source {
		if !seen[item] {
			seen[item] = true
			result = append(result, item)
		}
	}

	return result
}

// mergeParameters merges parameter lists
func mergeParameters(target, source []spec.Parameter) []spec.Parameter {
	if len(source) == 0 {
		return target
	}

	if len(target) == 0 {
		return source
	}

	// Create a map for quick lookup by name and in
	paramMap := make(map[string]int)
	for i, param := range target {
		key := param.Name + ":" + param.In
		paramMap[key] = i
	}

	// Merge or append source parameters
	for _, sourceParam := range source {
		key := sourceParam.Name + ":" + sourceParam.In
		if idx, exists := paramMap[key]; exists {
			// Merge existing parameter
			mergeParameter(&target[idx], &sourceParam)
		} else {
			// Add new parameter
			target = append(target, sourceParam)
			paramMap[key] = len(target) - 1
		}
	}

	return target
}

// mergeParameter merges two spec.Parameter objects
func mergeParameter(target, source *spec.Parameter) {
	if source.Description != "" {
		target.Description = source.Description
	}

	if source.Name != "" {
		target.Name = source.Name
	}

	if source.In != "" {
		target.In = source.In
	}

	if source.Required {
		target.Required = source.Required
	}

	if source.AllowEmptyValue {
		target.AllowEmptyValue = source.AllowEmptyValue
	}

	// Merge schema (for body parameters)
	if source.Schema != nil && target.Schema != nil {
		mergeSchemas(target.Schema, source.Schema)
	} else if source.Schema != nil {
		target.Schema = source.Schema
	}

	// Merge items (for query/header parameters)
	if source.Items != nil && target.Items != nil {
		mergeItems(target.Items, source.Items)
	} else if source.Items != nil {
		target.Items = source.Items
	}

	// Merge collection format
	if source.CollectionFormat != "" {
		target.CollectionFormat = source.CollectionFormat
	}

	// Merge default value
	if source.Default != nil {
		target.Default = source.Default
	}

	// Merge enum values
	target.Enum = mergeInterfaces(target.Enum, source.Enum)

	// Merge validation properties
	if source.Maximum != nil {
		target.Maximum = source.Maximum
	}
	if source.ExclusiveMaximum {
		target.ExclusiveMaximum = source.ExclusiveMaximum
	}
	if source.Minimum != nil {
		target.Minimum = source.Minimum
	}
	if source.ExclusiveMinimum {
		target.ExclusiveMinimum = source.ExclusiveMinimum
	}
	if source.MaxLength != nil {
		target.MaxLength = source.MaxLength
	}
	if source.MinLength != nil {
		target.MinLength = source.MinLength
	}
	if source.Pattern != "" {
		target.Pattern = source.Pattern
	}
	if source.MaxItems != nil {
		target.MaxItems = source.MaxItems
	}
	if source.MinItems != nil {
		target.MinItems = source.MinItems
	}
	if source.UniqueItems {
		target.UniqueItems = source.UniqueItems
	}
	if source.MultipleOf != nil {
		target.MultipleOf = source.MultipleOf
	}
}

// mergeItems merges spec.Items (for array parameters)
func mergeItems(target, source *spec.Items) {
	if target == nil || source == nil {
		return
	}

	if source.Type != "" {
		target.Type = source.Type
	}
	if source.Format != "" {
		target.Format = source.Format
	}
	if source.Items != nil {
		if target.Items == nil {
			target.Items = &spec.Items{}
		}
		mergeItems(target.Items, source.Items)
	}
	if source.CollectionFormat != "" {
		target.CollectionFormat = source.CollectionFormat
	}
	if source.Default != nil {
		target.Default = source.Default
	}
	target.Enum = mergeInterfaces(target.Enum, source.Enum)
	if source.Maximum != nil {
		target.Maximum = source.Maximum
	}
	if source.ExclusiveMaximum {
		target.ExclusiveMaximum = source.ExclusiveMaximum
	}
	if source.Minimum != nil {
		target.Minimum = source.Minimum
	}
	if source.ExclusiveMinimum {
		target.ExclusiveMinimum = source.ExclusiveMinimum
	}
	if source.MaxLength != nil {
		target.MaxLength = source.MaxLength
	}
	if source.MinLength != nil {
		target.MinLength = source.MinLength
	}
	if source.Pattern != "" {
		target.Pattern = source.Pattern
	}
	if source.MaxItems != nil {
		target.MaxItems = source.MaxItems
	}
	if source.MinItems != nil {
		target.MinItems = source.MinItems
	}
	if source.UniqueItems {
		target.UniqueItems = source.UniqueItems
	}
	if source.MultipleOf != nil {
		target.MultipleOf = source.MultipleOf
	}
}

// mergeResponses merges two spec.Responses objects
func mergeResponses(target, source *spec.Responses) {
	if target.StatusCodeResponses == nil {
		target.StatusCodeResponses = make(map[int]spec.Response)
	}

	// Merge status code responses
	for statusCode, sourceResponse := range source.StatusCodeResponses {
		if targetResponse, exists := target.StatusCodeResponses[statusCode]; exists {
			mergeResponse(&targetResponse, &sourceResponse)
			target.StatusCodeResponses[statusCode] = targetResponse
		} else {
			target.StatusCodeResponses[statusCode] = sourceResponse
		}
	}

	// Merge default response
	if source.Default != nil {
		if target.Default == nil {
			target.Default = &spec.Response{}
		}
		mergeResponse(target.Default, source.Default)
	}
}

// mergeResponse merges two spec.Response objects
func mergeResponse(target, source *spec.Response) {
	if source.Description != "" {
		target.Description = source.Description
	}

	// Merge schemas
	if source.Schema != nil {
		if target.Schema == nil {
			target.Schema = &spec.Schema{}
		}
		mergeSchemas(target.Schema, source.Schema)
	}

	// Merge headers
	if target.Headers == nil {
		target.Headers = make(map[string]spec.Header)
	}
	for name, sourceHeader := range source.Headers {
		if targetHeader, exists := target.Headers[name]; exists {
			mergeHeader(&targetHeader, &sourceHeader)
			target.Headers[name] = targetHeader
		} else {
			target.Headers[name] = sourceHeader
		}
	}

	// Merge examples
	if target.Examples == nil {
		target.Examples = make(map[string]interface{})
	}
	for mimeType, example := range source.Examples {
		if _, exists := target.Examples[mimeType]; !exists {
			target.Examples[mimeType] = example
		}
	}
}

// mergeHeader merges two spec.Header objects
func mergeHeader(target, source *spec.Header) {
	if source.Description != "" {
		target.Description = source.Description
	}

	if source.Type != "" {
		target.Type = source.Type
	}

	if source.Format != "" {
		target.Format = source.Format
	}

	if source.Items != nil {
		if target.Items == nil {
			target.Items = &spec.Items{}
		}
		mergeItems(target.Items, source.Items)
	}

	if source.CollectionFormat != "" {
		target.CollectionFormat = source.CollectionFormat
	}

	if source.Default != nil {
		target.Default = source.Default
	}

	target.Enum = mergeInterfaces(target.Enum, source.Enum)

	if source.Maximum != nil {
		target.Maximum = source.Maximum
	}
	if source.ExclusiveMaximum {
		target.ExclusiveMaximum = source.ExclusiveMaximum
	}
	if source.Minimum != nil {
		target.Minimum = source.Minimum
	}
	if source.ExclusiveMinimum {
		target.ExclusiveMinimum = source.ExclusiveMinimum
	}
	if source.MaxLength != nil {
		target.MaxLength = source.MaxLength
	}
	if source.MinLength != nil {
		target.MinLength = source.MinLength
	}
	if source.Pattern != "" {
		target.Pattern = source.Pattern
	}
	if source.MaxItems != nil {
		target.MaxItems = source.MaxItems
	}
	if source.MinItems != nil {
		target.MinItems = source.MinItems
	}
	if source.UniqueItems {
		target.UniqueItems = source.UniqueItems
	}
	if source.MultipleOf != nil {
		target.MultipleOf = source.MultipleOf
	}
}

// mergeSecurityRequirements merges security requirements
func mergeSecurityRequirements(target, source []map[string][]string) []map[string][]string {
	if len(source) == 0 {
		return target
	}

	if len(target) == 0 {
		return source
	}

	// Simple merge: combine both lists
	result := make([]map[string][]string, 0, len(target)+len(source))
	result = append(result, target...)
	result = append(result, source...)

	return result
}

// mergeInterfaces merges two interface slices without duplicates
func mergeInterfaces(target, source []interface{}) []interface{} {
	if len(source) == 0 {
		return target
	}

	if len(target) == 0 {
		return source
	}

	seen := make(map[interface{}]bool)
	result := make([]interface{}, 0, len(target)+len(source))

	// Add target items
	for _, item := range target {
		if !seen[item] {
			seen[item] = true
			result = append(result, item)
		}
	}

	// Add source items
	for _, item := range source {
		if !seen[item] {
			seen[item] = true
			result = append(result, item)
		}
	}

	return result
}

// mergeVendorExtensions merges vendor extensions (x-* fields)
func mergeVendorExtensions(target, source *spec.VendorExtensible) {
	if target.Extensions == nil {
		target.Extensions = make(map[string]interface{})
	}

	for key, value := range source.Extensions {
		if _, exists := target.Extensions[key]; !exists {
			target.Extensions[key] = value
		}
	}
}
