package shimbuild

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stubbedev/maestro/internal/classmap"
)

// BodiesFile is the record of the upstream method bodies the shim mirrors
// and the Composer release each was last reviewed against
// (docs/PLUGINS.md §9.2), relative to the plugin package.
const BodiesFile = "testdata/apibodies.txt"

// Unreviewed is the review of a body that changed upstream, or is new,
// since the shim's copy was last checked against it.
const Unreviewed = "unreviewed"

// Review is a mirrored method's upstream body hash and the Composer
// release the shim's copy was last reviewed against.
type Review struct {
	Hash     string
	Reviewed string
}

// ParseBodies reads the output of `reflect.php bodies` into the body hash
// of every method, keyed Class::method.
func ParseBodies(data []byte) (map[string]string, error) {
	var classes map[string]map[string]string
	if err := json.Unmarshal(data, &classes); err != nil {
		return nil, fmt.Errorf("parsing the method bodies: %w", err)
	}

	hashes := map[string]string{}
	for class, methods := range classes {
		for method, hash := range methods {
			hashes[class+"::"+method] = hash
		}
	}

	return hashes, nil
}

// MirroredClasses are the Composer classes the shim implements by hand
// (its src/ directory), whose method bodies it mirrors.
func MirroredClasses(shimDir string) (map[string]bool, error) {
	m, err := classmap.CreateMap(filepath.Join(shimDir, SrcDir))
	if err != nil {
		return nil, fmt.Errorf("mapping the shim's classes: %w", err)
	}

	classes := map[string]bool{}
	for class := range m.Map() {
		if strings.HasPrefix(class, `Composer\`) {
			classes[class] = true
		}
	}

	return classes, nil
}

// MirroredBodies keeps the hashes of the methods of the mirrored classes.
func MirroredBodies(hashes map[string]string, mirrored map[string]bool) map[string]string {
	out := map[string]string{}
	for key, hash := range hashes {
		class, _, _ := strings.Cut(key, "::")
		if mirrored[class] {
			out[key] = hash
		}
	}

	return out
}

// MergeReviews records the current upstream hashes: a body whose hash is
// unchanged keeps its review, a changed or new one is Unreviewed, and a
// method no longer mirrored is dropped.
func MergeReviews(old map[string]Review, hashes map[string]string) map[string]Review {
	out := make(map[string]Review, len(hashes))
	for key, hash := range hashes {
		reviewed := Unreviewed
		if prev, ok := old[key]; ok && prev.Hash == hash {
			reviewed = prev.Reviewed
		}
		out[key] = Review{Hash: hash, Reviewed: reviewed}
	}

	return out
}

// ParseReviews reads BodiesFile's lines: `Class::method sha256 release`.
func ParseReviews(data []byte) (map[string]Review, error) {
	reviews := map[string]Review{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; sc.Scan(); n++ {
		fields := strings.Fields(sc.Text())
		if len(fields) != 3 || !strings.Contains(fields[0], "::") {
			return nil, fmt.Errorf("%s:%d: want `Class::method sha256 release`, got %q", BodiesFile, n, sc.Text())
		}
		if _, dup := reviews[fields[0]]; dup {
			return nil, fmt.Errorf("%s:%d: %s is listed twice", BodiesFile, n, fields[0])
		}
		reviews[fields[0]] = Review{Hash: fields[1], Reviewed: fields[2]}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("reading %s: %w", BodiesFile, err)
	}

	return reviews, nil
}

// ReadReviews reads the reviews in file.
func ReadReviews(file string) (map[string]Review, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("reading the method body reviews: %w", err)
	}

	return ParseReviews(data)
}

// FormatReviews writes reviews as BodiesFile's lines, sorted.
func FormatReviews(reviews map[string]Review) []byte {
	var b bytes.Buffer
	for _, key := range slices.Sorted(maps.Keys(reviews)) {
		r := reviews[key]
		b.WriteString(key + " " + r.Hash + " " + r.Reviewed + "\n")
	}

	return b.Bytes()
}
