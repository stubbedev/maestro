package jsonschema

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/stubbedev/maestro/internal/json/res"
	"github.com/stubbedev/maestro/internal/php"
)

func refTo(uri string) *php.Object {
	o := php.NewObject()
	o.Set("$ref", uri)

	return o
}

// The embedded schemas are shared between validators; validating
// concurrently must neither race nor change them.
func TestValidatorConcurrent(t *testing.T) {
	doc, _ := php.JSONDecode(`{"name": "Foo/Bar", "require": {"a/b": 1}, "repositories": [{"type": "vcs"}], "config": {"policy": {"x": true}}}`, false)
	want, err := NewValidator(resRetriever).Validate(doc, refTo(res.ComposerSchemaURI))
	if err != nil || len(want) == 0 {
		t.Fatalf("got %v, %v", want, err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				got, err := NewValidator(resRetriever).Validate(doc, refTo(res.ComposerSchemaURI))
				if err != nil || formatErrors(got) != formatErrors(want) {
					t.Errorf("got %s, %v", formatErrors(got), err)
				}
			}
		})
	}
	wg.Wait()
}

func TestValidatorDoesNotModifyArguments(t *testing.T) {
	schemaText := `{"definitions": {"a": {"type": "integer"}}, "properties": {"x": {"$ref": "#/definitions/a"}}}`
	schema, _ := php.JSONDecode(schemaText, false)
	doc, _ := php.JSONDecode(`{"x": "s"}`, false)
	errs, err := NewValidator(nil).Validate(doc, schema)
	if err != nil || len(errs) != 1 || errs[0].Message != "String value found, but an integer is required" {
		t.Fatalf("got %+v, %v", errs, err)
	}
	if got, _ := php.JSONEncode(schema, php.JSONUnescapedSlashes); got != `{"definitions":{"a":{"type":"integer"}},"properties":{"x":{"$ref":"#/definitions/a"}}}` {
		t.Errorf("schema modified: %s", got)
	}
}

func TestValidatorRetrieverErrors(t *testing.T) {
	failing := errors.New("JSON schema not found at file:///missing.json")
	_, err := NewValidator(func(string) (string, error) { return "", failing }).Validate(php.NewObject(), refTo("file:///missing.json"))
	if !errors.Is(err, failing) {
		t.Errorf("got %v", err)
	}

	_, err = NewValidator(func(string) (string, error) { return "{", nil }).Validate(php.NewObject(), refTo("file:///broken.json"))
	if err == nil || err.Error() != "JSON syntax is malformed" {
		t.Errorf("got %v", err)
	}

	_, err = NewValidator(resRetriever).Validate(php.NewObject(), refTo(res.ComposerSchemaURI+"#/nope"))
	if err == nil || err.Error() != "File: "+res.ComposerSchemaURI+" is found, but could not resolve fragment: #/nope" {
		t.Errorf("got %v", err)
	}
}

func TestResolveURI(t *testing.T) {
	cases := []struct{ uri, base, want string }{
		{"#/definitions/a", "internal://provided-schema/", "internal://provided-schema/#/definitions/a"},
		{"./composer-schema.json", res.LockSchemaURI, res.ComposerSchemaURI},
		{"../x.json#/a", "file:///a/b/c.json", "file:///a/x.json#/a"},
		{"/abs.json", "http://h/a/b", "http://h/abs.json"},
		{"https://other/x", "file:///a", "https://other/x"},
		{"", "file:///a", "file:///a"},
		{"b.json#/x", "http://h", "http://h/b.json#/x"},
		{"", "file:///a#frag", "file:///a"},
		{"#x", "urn:example:root", "urn:example:root#x"},
		{"#x", "urn:example:root#old", "urn:example:root#x"},
		{"../../../x.json", "http://h/a/b", "http://h/x.json"},
		{"../../x.json", "file:///a/b.json", "file:///x.json"},
		{"b.json", "http://h/a?q=1", "http://h/b.json"},
		{"#f", "http://h/a?q=1", "http://h/a?q=1#f"},
		{"?r=2", "http://h/a?q=1#g", "http://h/a?r=2"},
	}
	for _, c := range cases {
		if got, _ := resolveURI(c.uri, c.base, true); got != c.want {
			t.Errorf("resolveURI(%q, %q) = %q, want %q", c.uri, c.base, got, c.want)
		}
	}
}

func TestValidatorFloatLimitsAreNotCastToInt(t *testing.T) {
	cases := []struct {
		name, input, schema, message, constraint, param string
		value                                           float64
	}{
		{"Float divisibleBy is reported without being cast to int", `{"value": 35}`, `{"type": "object", "properties": {"value": {"type": "integer", "divisibleBy": 1.5}}}`, "Is not divisible by 1.5", "divisibleBy", "divisibleBy", 1.5},
		{"Float minimum is reported without being cast to int", `{"value": 1.2}`, `{"properties": {"value": {"type": "number", "minimum": 1.5}}}`, "Must have a minimum value greater than or equal to 1.5", "minimum", "minimum", 1.5},
		{"Float exclusive minimum is reported without being cast to int", `{"value": 1.5}`, `{"properties": {"value": {"type": "number", "minimum": 1.5, "exclusiveMinimum": true}}}`, "Must have a minimum value greater than 1.5", "exclusiveMinimum", "minimum", 1.5},
		{"Float maximum is reported without being cast to int", `{"value": 2.7}`, `{"properties": {"value": {"type": "number", "maximum": 2.5}}}`, "Must have a maximum value less than or equal to 2.5", "maximum", "maximum", 2.5},
		{"Float exclusive maximum is reported without being cast to int", `{"value": 2.5}`, `{"properties": {"value": {"type": "number", "maximum": 2.5, "exclusiveMaximum": true}}}`, "Must have a maximum value less than 2.5", "exclusiveMaximum", "maximum", 2.5},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			doc, err := php.JSONDecode(c.input, false)
			if err != nil {
				t.Fatal(err)
			}
			schema, err := php.JSONDecode(c.schema, false)
			if err != nil {
				t.Fatal(err)
			}
			errs, err := NewValidator(nil).Validate(doc, schema)
			if err != nil {
				t.Fatal(err)
			}
			if len(errs) != 1 {
				t.Fatalf("got %+v", errs)
			}
			e := errs[0]
			if e.Property != "value" || e.Pointer != "/value" || e.Message != c.message || e.Context != ErrorDocumentValidation || e.Constraint.Name != c.constraint {
				t.Errorf("got %+v", e)
			}
			if got, ok := e.Constraint.Params.Get(c.param); !ok || got != any(c.value) || e.Constraint.Params.Len() != 1 {
				t.Errorf("params %+v", e.Constraint.Params)
			}
		})
	}
}

func TestValidatorNestedIDsChangeTheBaseURI(t *testing.T) {
	schema, _ := php.JSONDecode(`{"definitions":{"a":{"$id":"http://example.com/nested/","definitions":{"b":{"$id":"item.json","type":"integer"}}}},"properties":{"x":{"$ref":"http://example.com/nested/item.json"}}}`, false)
	doc, _ := php.JSONDecode(`{"x":"s"}`, false)
	errs, err := NewValidator(nil).Validate(doc, schema)
	if err != nil || len(errs) != 1 || errs[0].Message != "String value found, but an integer is required" {
		t.Fatalf("got %+v, %v", errs, err)
	}
}

func validationMessages(t *testing.T, schemaText, docText string) []string {
	t.Helper()
	schema, err := php.JSONDecode(schemaText, false)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := php.JSONDecode(docText, false)
	if err != nil {
		t.Fatal(err)
	}
	errs, err := NewValidator(nil).Validate(doc, schema)
	if err != nil {
		t.Fatalf("Validate(%s, %s): %v", docText, schemaText, err)
	}
	messages := make([]string, len(errs))
	for i, e := range errs {
		messages[i] = e.Property + ": " + e.Message
	}

	return messages
}

func assertMessages(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestValidatorEnumDoesNotMatchNumericStringsToNumbers(t *testing.T) {
	schema := `{"properties":{"x":{"enum":[1, "2", 3.5]}}}`
	for _, doc := range []string{`{"x":1}`, `{"x":1.0}`, `{"x":"2"}`, `{"x":3.5}`} {
		assertMessages(t, validationMessages(t, schema, doc))
	}
	for _, doc := range []string{`{"x":"1"}`, `{"x":2}`, `{"x":"3.5"}`} {
		assertMessages(t, validationMessages(t, schema, doc), "x: Does not have a value in the enumeration [1,\"2\",3.5]")
	}
}

func TestValidatorAdditionalItemsRecheckKeepsItemsErrorsOnlyWhenBothFail(t *testing.T) {
	schema := `{"properties":{"x":{"items":{"type":"integer"},"additionalItems":{"type":"string"}}}}`
	assertMessages(t, validationMessages(t, schema, `{"x":["a", 1, "b"]}`))
	assertMessages(t, validationMessages(t, schema, `{"x":["a", true, "b", null]}`),
		"x[1]: Boolean value found, but an integer is required",
		"x[3]: NULL value found, but an integer is required",
	)
}

func TestValidatorResolvesPlainNameFragmentIDs(t *testing.T) {
	schema := `{"definitions":{"a":{"id":"#int","type":"integer"}},"properties":{"x":{"$ref":"#int"}}}`
	assertMessages(t, validationMessages(t, schema, `{"x":1}`))
	assertMessages(t, validationMessages(t, schema, `{"x":"s"}`), "x: String value found, but an integer is required")
}

func TestValidatorResolvesDraft201909Anchors(t *testing.T) {
	schema := `{"$schema":"https://json-schema.org/draft/2019-09/schema","$defs":{"a":{"$anchor":"int","type":"integer"}},"properties":{"x":{"$ref":"#int"}}}`
	assertMessages(t, validationMessages(t, schema, `{"x":"s"}`), "x: String value found, but an integer is required")
}

func TestValidatorUnknownAnchorFails(t *testing.T) {
	schema, _ := php.JSONDecode(`{"properties":{"x":{"$ref":"#nope"}}}`, false)
	doc, _ := php.JSONDecode(`{"x":1}`, false)
	_, err := NewValidator(nil).Validate(doc, schema)
	if err == nil || err.Error() != "File: internal://provided-schema/ is found, but could not resolve anchor: #nope" {
		t.Errorf("got %v", err)
	}
}

func TestValidatorDraft201909RefResolvesAgainstSiblingID(t *testing.T) {
	schema := `{"$schema":"https://json-schema.org/draft/2019-09/schema","$id":"http://example.com/root.json","$defs":{"b":{"$id":"http://example.com/other/item.json","type":"integer"}},"properties":{"x":{"$id":"http://example.com/other/","$ref":"item.json"}}}`
	assertMessages(t, validationMessages(t, schema, `{"x":"s"}`), "x: String value found, but an integer is required")
}

func TestValidatorLengthCountsIllFormedSubsequencesOnce(t *testing.T) {
	schema, _ := php.JSONDecode(`{"properties":{"x":{"type":"string","maxLength":2}}}`, false)
	cases := []struct {
		value string
		errs  int
	}{
		{"\xe2\x82\xe2\x82", 0},
		{"\xe0\x80\x80", 1},
	}
	for _, c := range cases {
		doc := php.NewObject()
		doc.Set("x", c.value)
		errs, err := NewValidator(nil).Validate(doc, schema)
		if err != nil || len(errs) != c.errs {
			t.Errorf("%q: got %+v, %v", c.value, errs, err)
		}
	}
}

func TestIsRfc3339_FractionalSecondsBeyondMicroseconds(t *testing.T) {
	if !isRfc3339("2020-01-01T10:00:00.1234567Z") {
		t.Error("seven fractional digits are truncated to microseconds, not rejected")
	}
}

func TestIsValidRelativeReference_PercentNeedsTwoHexDigits(t *testing.T) {
	if isValidRelativeReference("a%zz") {
		t.Error("a%zz is not a valid relative reference")
	}
	if !isValidRelativeReference("a%2Fb") {
		t.Error("a%2Fb is a valid relative reference")
	}
}
