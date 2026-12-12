package upstream

import (
	"bytes"
	"regexp"
	"testing"
)

// TestGeneratedHeadersAreStandard: a file in internal/ that starts as a
// generated one has the header on its first line in the form Go
// recognises (https://go.dev/s/generatedcode), so gofmt, vet and linters
// treat it as generated.
func TestGeneratedHeadersAreStandard(t *testing.T) {
	standard := regexp.MustCompile(`^// Code generated .* DO NOT EDIT\.$`)
	walkSources(t, "../../internal", func(path string, data []byte) {
		if !generated.Match(data) {
			return
		}
		first, _, _ := bytes.Cut(data, []byte("\n"))
		if !standard.Match(bytes.TrimSuffix(first, []byte("\r"))) {
			t.Errorf("%s starts with %q; the header must be one line matching %s", path, first, standard)
		}
	})
}
