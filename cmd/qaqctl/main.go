// Command qaqctl provides operational commands for the QAQ services.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
)

const schemaVersion = "1"

type errorResponse struct {
	SchemaVersion string        `json:"schema_version"`
	OK            bool          `json:"ok"`
	Error         *apierr.Error `json:"error"`
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	result, err := execute(args)
	if err != nil {
		_ = writeJSON(stderr, newErrorResponse(err))
		return 1
	}
	if err := writeJSON(stdout, result); err != nil {
		_ = writeJSON(stderr, newErrorResponse(fmt.Errorf("encode output: %w", err)))
		return 1
	}
	return 0
}

func newErrorResponse(err error) errorResponse {
	envelope := apierr.FromError(err, "")
	if envelope == nil {
		envelope = apierr.New(apierr.CodeInternal, "internal error")
	}
	if envelope.Details == nil {
		clone := *envelope
		clone.Details = make(map[string]any)
		envelope = &clone
	}
	return errorResponse{SchemaVersion: schemaVersion, OK: false, Error: envelope}
}

func writeJSON(writer io.Writer, value any) error {
	encoder := json.NewEncoder(writer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}
