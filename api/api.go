// Package api is the contract of stonksnitch's HTTP API: the OpenAPI
// description and the request, response and handler types generated from
// it. internal/server implements StrictServerInterface.
package api

import _ "embed"

//go:generate go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.9.0 -config oapi-codegen.yaml openapi.yaml

// Spec is the OpenAPI description, as served at /api/v1/openapi.yaml.
//
//go:embed openapi.yaml
var Spec []byte
