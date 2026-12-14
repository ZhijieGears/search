package ops

import (
	"fmt"
	"net/http"

	gearkit "github.com/ZhijieGears/gearkit/go"
)

// The codes of contract/openapi.yaml besides those every Gear has.
const (
	CodeIndexNotFound     = "search.index_not_found"
	CodeIndexExists       = "search.index_exists"
	CodeModelMismatch     = "search.model_mismatch"
	CodeNoVectors         = "search.no_vectors"
	CodeRebuildRunning    = "search.rebuild_running"
	CodeNoRebuild         = "search.no_rebuild"
	CodeRebuildIncomplete = "search.rebuild_incomplete"
)

type RequestError struct {
	Status       int
	Code, Detail string
}

func (e *RequestError) Error() string { return e.Code + ": " + e.Detail }

func invalid(format string, args ...any) error {
	return &RequestError{http.StatusBadRequest, gearkit.CodeInvalidRequest, fmt.Sprintf(format, args...)}
}

func conflict(code, format string, args ...any) error {
	return &RequestError{http.StatusConflict, code, fmt.Sprintf(format, args...)}
}

func notFound(index string) error {
	return &RequestError{http.StatusNotFound, CodeIndexNotFound, fmt.Sprintf("there is no index %s", index)}
}
