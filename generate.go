// Package notion holds the go:generate directive that runs api/fetch.go, which rebuilds api/openapi.json and
// generates the client in pkg/notion from it.
package notion

//go:generate go run api/fetch.go
