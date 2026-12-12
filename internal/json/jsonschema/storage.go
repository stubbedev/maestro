// Ports src/JsonSchema/SchemaStorage.php, src/JsonSchema/Uri/UriResolver.php,
// src/JsonSchema/Uri/UriRetriever.php and src/JsonSchema/Entity/JsonPointer.php
// of justinrainbow/json-schema 6.16.0.

package jsonschema

import (
	"errors"
	"os"
	"strings"
	"sync"

	"github.com/stubbedev/maestro/internal/json/res"
	"github.com/stubbedev/maestro/internal/php"
)

// InternalProvidedSchemaURI is SchemaStorage::INTERNAL_PROVIDED_SCHEMA_URI.
const InternalProvidedSchemaURI = "internal://provided-schema/"

// Draft identifiers (DraftIdentifiers::DRAFT_3, DRAFT_4, DRAFT_2019_09,
// DRAFT_2020_12) without fragment.
const (
	draft3NoFragment      = "http://json-schema.org/draft-03/schema"
	draft4NoFragment      = "http://json-schema.org/draft-04/schema"
	draft201909NoFragment = "https://json-schema.org/draft/2019-09/schema"
	draft202012NoFragment = "https://json-schema.org/draft/2020-12/schema"
)

// SchemaError is an exception json-schema throws while loading or resolving
// a schema (ResourceNotFoundException, UnresolvableJsonPointerException,
// UriResolverException, JsonDecodingException, InvalidArgumentException,
// UnexpectedValueException).
type SchemaError struct{ Message string }

func (e *SchemaError) Error() string { return e.Message }

// fail aborts the validation with err, as a PHP exception would; Validate
// recovers it.
func fail(msg string) { panic(&SchemaError{Message: msg}) }

// failErr aborts the validation with an error returned by the Retriever.
func failErr(err error) { panic(retrieverError{err}) }

type retrieverError struct{ err error }

// addSchema ports SchemaStorage::addSchema. schema is owned by the
// storage: callers clone what they must not see modified.
func (v *Validator) addSchema(id string, schema any, retrieve bool) {
	if retrieve {
		if cached, ok := v.embeddedFor(id); ok {
			v.schemas[id] = cached
			return
		}
		schema = v.retrieveURI(id)
	}

	if a, ok := schema.(*php.Array); ok {
		schema = arrayToObjectRecursive(a)
	}

	// workaround for bug in draft-03 & draft-04 meta-schemas (id & $ref defined with incorrect format)
	if o, ok := schema.(*php.Object); ok {
		if id, ok := o.Get("id"); ok {
			if s, _ := id.(string); s == draft4NoFragment+"#" || s == draft3NoFragment+"#" {
				setPath(o, "properties", "id", "format")
				if s == draft3NoFragment+"#" {
					setPath(o, "properties", "$ref", "format")
				}
			}
		}
	}

	baseID := id
	if o, ok := schema.(*php.Object); ok {
		baseID = v.registerIdentifiers(o, id)
	}

	v.scanMembersForSubschemas(schema, baseID, "")
	v.expandRefs(schema, id, "", false)
	v.schemas[id] = schema
}

// setPath performs $o->a->b->c = 'uri-reference' where the objects exist.
func setPath(o *php.Object, a, b, c string) {
	x, _ := o.Get(a)
	xo, ok := x.(*php.Object)
	if !ok {
		return
	}
	y, _ := xo.Get(b)
	if yo, ok := y.(*php.Object); ok {
		yo.Set(c, "uri-reference")
	}
}

// arrayToObjectRecursive ports BaseConstraint::arrayToObjectRecursive.
func arrayToObjectRecursive(a *php.Array) any {
	json, err := php.JSONEncode(a, 0)
	if err != nil {
		fail("Unable to encode schema array as JSON: " + err.Error())
	}
	v, _ := php.JSONDecode(json, false)
	if arr, ok := v.(*php.Array); ok {
		return php.ObjectFromArray(arr)
	}

	return v
}

// expandRefs ports SchemaStorage::expandRefs; parentProperty is the last
// entry of PHP's $propertyStack ("" when empty). refSeesSiblingID is true
// below a draft 2019-09 or 2020-12 $schema, where a $ref resolves against
// the id beside it.
func (v *Validator) expandRefs(schema any, parentID, parentProperty string, refSeesSiblingID bool) {
	o, ok := schema.(*php.Object)
	if !ok {
		if a, ok := schema.(*php.Array); ok {
			for _, member := range a.All() {
				v.expandRefs(member, parentID, "", refSeesSiblingID)
			}
		}
		return
	}

	if draft, ok := o.Get("$schema"); ok {
		if s, ok := draft.(string); ok {
			s = php.RtrimSet(s, "#")
			refSeesSiblingID = s == draft201909NoFragment || s == draft202012NoFragment
		}
	}

	childID := baseURIOf(o, parentID)

	if ref, ok := o.Get("$ref"); ok {
		if s, ok := ref.(string); ok {
			base := parentID
			if refSeesSiblingID {
				base = childID
			}
			resolved, _ := resolveURI(s, base, true)
			if !isAnchorReference(resolved) {
				resolved = parsePointer(resolved).String()
			}
			o.Set("$ref", resolved)
		}
	}

	for name, member := range o.All() {
		if (name == "enum" || name == "const") && !isSchemaMapKeyword(parentProperty) {
			continue
		}
		v.expandRefs(member, childID, name, refSeesSiblingID)
	}
}

func isSchemaMapKeyword(keyword string) bool {
	switch keyword {
	case "properties", "patternProperties", "definitions", "$defs", "dependencies", "dependentSchemas":
		return true
	}

	return false
}

// scanMembersForSubschemas ports SchemaStorage::scanMembersForSubschemas.
func (v *Validator) scanMembersForSubschemas(schema any, parentID, parentProperty string) {
	var all func(yield func(string, any) bool)
	switch s := schema.(type) {
	case *php.Object:
		all = s.All()
	case *php.Array:
		all = func(yield func(string, any) bool) {
			for k, val := range s.All() {
				if !yield(k.String(), val) {
					return
				}
			}
		}
	default:
		return
	}

	for name, member := range all {
		if (name == "enum" || name == "const") && !isSchemaMapKeyword(parentProperty) {
			continue
		}
		if a, ok := member.(*php.Array); ok {
			for _, item := range a.All() {
				v.registerAndScanSubschema(item, parentID, name)
			}
			continue
		}
		v.registerAndScanSubschema(member, parentID, name)
	}
}

func (v *Validator) registerAndScanSubschema(subSchema any, parentID, parentProperty string) {
	o, ok := subSchema.(*php.Object)
	if !ok {
		v.scanMembersForSubschemas(subSchema, parentID, parentProperty)

		return
	}

	v.scanMembersForSubschemas(o, v.registerIdentifiers(o, parentID), parentProperty)
}

// registerIdentifiers ports SchemaStorage::registerIdentifiers: it
// registers the names o declares (an id that is more than a fragment as a
// schema, a plain-name fragment id or $anchor as an anchor) and returns the
// base URI for its members.
func (v *Validator) registerIdentifiers(o *php.Object, parentID string) string {
	baseID := baseURIOf(o, parentID)

	if schemaID, ok := findSchemaIDInObject(o); ok && schemaID != "" {
		resolvedID, _ := resolveURI(schemaID, parentID, true)
		if schemaID[0] != '#' {
			v.schemas[baseID] = o
		}
		if isAnchorReference(resolvedID) {
			v.anchors[resolvedID] = o
		}
	}

	if anchor, ok := o.Get("$anchor"); ok {
		if s, ok := anchor.(string); ok {
			resolved, _ := resolveURI("#"+s, baseID, true)
			v.anchors[resolved] = o
		}
	}

	return baseID
}

// baseURIOf ports SchemaStorage::baseUriOf: o's id resolved against
// parentID, without its fragment.
func baseURIOf(o *php.Object, parentID string) string {
	schemaID, ok := findSchemaIDInObject(o)
	if !ok || schemaID == "" || schemaID == parentID {
		return parentID
	}
	resolved, _ := resolveURI(schemaID, parentID, true)
	base, _, _ := strings.Cut(resolved, "#")

	return base
}

// isAnchorReference ports SchemaStorage::isAnchorReference: whether the
// fragment of uri is a plain name rather than a JSON pointer.
func isAnchorReference(uri string) bool {
	_, fragment, _ := strings.Cut(uri, "#")

	return fragment != "" && fragment[0] != '/'
}

// resolveAnchor ports SchemaStorage::resolveAnchor.
func (v *Validator) resolveAnchor(ref string, stack *refFrame) any {
	filename, fragment, _ := strings.Cut(ref, "#")
	if filename != "" {
		v.getSchema(filename)
	}

	o, ok := v.anchors[ref]
	if !ok {
		fail("File: " + filename + " is found, but could not resolve anchor: #" + fragment)
	}

	return v.resolveRefSchema(o, stack)
}

// findSchemaIDInObject ports SchemaStorage::findSchemaIdInObject.
func findSchemaIDInObject(o *php.Object) (string, bool) {
	if id, ok := o.Get("id"); ok {
		if s, ok := id.(string); ok {
			return s, true
		}
	}
	if id, ok := o.Get("$id"); ok {
		if s, ok := id.(string); ok {
			return s, true
		}
	}

	return "", false
}

// getSchema ports SchemaStorage::getSchema.
func (v *Validator) getSchema(id string) any {
	s, ok := v.schemas[id]
	if !ok {
		v.addSchema(id, nil, true)
		s = v.schemas[id]
	}

	return s
}

// resolveRef ports SchemaStorage::resolveRef. stack holds the schemas whose
// $ref is being followed, to detect loops.
func (v *Validator) resolveRef(ref string, stack *refFrame) any {
	if isAnchorReference(ref) {
		return v.resolveAnchor(ref, stack)
	}

	filename, fragment, _ := strings.Cut(ref, "#")
	if filename == "" {
		fail("Could not resolve fragment '" + parsePointer(ref).pathString() + "': no file is defined")
	}

	refSchema := v.getSchema(filename)
	for part := range strings.SplitSeq(php.TrimSet(fragment, "/"), "/") {
		if part = decodePointerPath(part); part == "" {
			continue
		}
		part = phpURLDecode(part)
		var child any
		found := false
		switch s := refSchema.(type) {
		case *php.Object:
			child, found = s.Get(part)
		case *php.Array:
			child, found = s.Get(part)
		}
		if !found {
			fail("File: " + filename + " is found, but could not resolve fragment: " + parsePointer(ref).pathString())
		}
		refSchema = v.resolveRefSchema(child, stack)
	}

	return refSchema
}

// refFrame is an entry of resolveRefSchema's $resolveStack.
type refFrame struct {
	schema *php.Object
	next   *refFrame
}

// phpURLDecode ports urldecode: "+" is a space, %XX a byte, and
// malformed % sequences are kept verbatim.
func phpURLDecode(s string) string {
	if !strings.ContainsAny(s, "%+") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '+':
			b.WriteByte(' ')
		case c == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]):
			b.WriteByte(unhex(s[i+1])<<4 | unhex(s[i+2]))
			i += 2
		default:
			b.WriteByte(c)
		}
	}

	return b.String()
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func unhex(c byte) byte {
	switch {
	case c >= 'a':
		return c - 'a' + 10
	case c >= 'A':
		return c - 'A' + 10
	}

	return c - '0'
}

// resolveRefSchema ports SchemaStorage::resolveRefSchema.
func (v *Validator) resolveRefSchema(refSchema any, stack *refFrame) any {
	o, ok := refSchema.(*php.Object)
	if !ok {
		return refSchema
	}
	if ref, ok := o.Get("$ref"); ok {
		if s, ok := ref.(string); ok {
			for f := stack; f != nil; f = f.next {
				if f.schema == o {
					fail("Dereferencing a pointer to " + s + " results in an infinite loop")
				}
			}

			return v.resolveRef(s, &refFrame{schema: o, next: stack})
		}
	}
	if o.Len() == 1 {
		if inner, ok := o.Get(""); ok {
			return inner
		}
	}

	return refSchema
}

// retrieveURI ports UriRetriever::retrieve($uri) (no base URI).
func (v *Validator) retrieveURI(uri string) any {
	resolvedURI, _ := resolveURI(uri, "", false)
	fetchURI := resolvedURI
	parts := parseURI(resolvedURI)
	if parts.hasFragment {
		parts.hasFragment = false
		fetchURI = parts.generate()
	}

	jsonSchema := v.loadSchema(fetchURI)

	usesDollarID := true
	if o, ok := jsonSchema.(*php.Object); ok {
		if d, ok := o.Get("$schema"); ok && d != nil {
			dialect := php.RtrimSet(php.ToString(d), "#")
			usesDollarID = dialect != draft3NoFragment && dialect != draft4NoFragment
		}
	}

	jsonSchema = resolvePointer(jsonSchema, resolvedURI)
	if o, ok := jsonSchema.(*php.Object); ok {
		if usesDollarID {
			o.Set("$id", resolvedURI)
		} else {
			o.Set("id", resolvedURI)
		}
	}

	return jsonSchema
}

// loadSchema ports UriRetriever::loadSchema.
func (v *Validator) loadSchema(fetchURI string) any {
	if s, ok := v.loaded[fetchURI]; ok {
		return s
	}
	if v.retrieve == nil {
		fail("JSON schema not found at " + fetchURI)
	}
	contents, err := v.retrieve(fetchURI)
	if err != nil {
		failErr(err)
	}
	schema, err := php.JSONDecode(contents, false)
	if err != nil {
		code := php.JSONErrorSyntax
		if jsonErr, ok := errors.AsType[*php.JSONError](err); ok {
			code = jsonErr.Code
		}
		fail(jsonDecodingMessage(code))
	}
	v.loaded[fetchURI] = schema

	return schema
}

// jsonDecodingMessage ports JsonDecodingException's messages.
func jsonDecodingMessage(code int) string {
	switch code {
	case php.JSONErrorDepth:
		return "The maximum stack depth has been exceeded"
	case php.JSONErrorStateMismatch:
		return "Invalid or malformed JSON"
	case php.JSONErrorCtrlChar:
		return "Control character error, possibly incorrectly encoded"
	case php.JSONErrorUTF8:
		return "Malformed UTF-8 characters, possibly incorrectly encoded"
	case php.JSONErrorSyntax:
		return "JSON syntax is malformed"
	}

	return "Syntax error"
}

// resolvePointer ports UriRetriever::resolvePointer.
func resolvePointer(jsonSchema any, uri string) any {
	parsed := parseURI(uri)
	if !parsed.hasFragment || !php.Truthy(parsed.fragment) {
		return jsonSchema
	}
	for el := range strings.SplitSeq(parsed.fragment, "/") {
		if !php.Truthy(el) {
			continue
		}
		el = strings.ReplaceAll(el, "~1", "/")
		el = strings.ReplaceAll(el, "~0", "~")
		o, _ := jsonSchema.(*php.Object)
		var next any
		if o != nil {
			next, _ = o.Get(el)
		}
		if !php.ToBool(next) {
			fail(`Fragment "` + parsed.fragment + `" not found in ` + uri)
		}
		jsonSchema = next
		if _, ok := jsonSchema.(*php.Object); !ok {
			fail(`Fragment part "` + el + `" is no object  in ` + uri)
		}
	}

	return jsonSchema
}

// uriParts is the result of UriResolver::parse.
type uriParts struct {
	scheme, authority, path, query, fragment string
	hasQuery, hasFragment                    bool
}

var uriRegexp = php.MustCompile(`|^(([^:/?#]+):)?(//([^/?#]*))?([^?#]*)(\?([^#]*))?(#(.*))?|`)

// parseURI ports UriResolver::parse.
func parseURI(uri string) uriParts {
	var p uriParts
	m, err := uriRegexp.Match(uri)
	if err != nil || m == nil {
		return p
	}
	// count($match) in PHP: trailing groups that did not participate are dropped.
	count := 0
	for i := m.Groups() - 1; i >= 0; i-- {
		if _, ok := m.Group(i); ok {
			count = i + 1
			break
		}
	}
	if count > 5 {
		p.scheme, p.authority, p.path = m.Get(2), m.Get(4), m.Get(5)
	}
	if count > 7 {
		p.query, p.hasQuery = m.Get(7), true
	}
	if count > 9 {
		p.fragment, p.hasFragment = m.Get(9), true
	}

	return p
}

// generate ports UriResolver::generate.
func (p uriParts) generate() string {
	uri := p.scheme + "://" + p.authority + p.path
	if p.hasQuery && p.query != "" {
		uri += "?" + p.query
	}
	if p.hasFragment {
		uri += "#" + p.fragment
	}

	return uri
}

var (
	schemeSlashes   = php.MustCompile(`|^[^/]+://|u`)
	schemeOnlyColon = php.MustCompile(`|^[a-z][a-z0-9+.\-]+:|i`)
)

// resolveURI ports UriResolver::resolve; hasBase false is a null base. The
// second result reports a null return (empty uri and null base).
func resolveURI(uri, baseURI string, hasBase bool) (string, bool) {
	// treat non-uri base as local file path
	if hasBase && !isFilterURL(baseURI) {
		slashes, _ := schemeSlashes.IsMatch(baseURI)
		colon, _ := schemeOnlyColon.IsMatch(baseURI)
		if !slashes && !colon {
			baseURI = localFileURI(baseURI)
		}
	}

	if uri == "" && baseURI == "" {
		return "", !hasBase
	}

	if strings.HasPrefix(uri, "#") && hasBase {
		base, _, _ := strings.Cut(baseURI, "#")
		return base + uri, false
	}

	components := parseURI(uri)
	if php.Truthy(components.scheme) {
		return uri, false
	}

	base := parseURI(baseURI)
	basePath := base.path
	if components.path != "" && basePath == "" && base.authority != "" {
		basePath = "/"
	}
	base.path = combineRelativePathWithBasePath(components.path, basePath)

	reference, _, _ := strings.Cut(uri, "#")
	hasQuery := strings.Contains(reference, "?")
	if components.path != "" || hasQuery {
		base.query, base.hasQuery = "", false
	}
	if hasQuery && components.query != "" {
		base.query, base.hasQuery = components.query, true
	}

	base.fragment, base.hasFragment = components.fragment, components.hasFragment

	return base.generate(), false
}

// isFilterURL approximates filter_var($uri, FILTER_VALIDATE_URL) for the
// URIs that do not contain "://": only mailto:, news: and file: URLs pass.
func isFilterURL(uri string) bool {
	scheme, rest, ok := strings.Cut(uri, ":")
	if !ok || rest == "" {
		return false
	}
	switch php.Strtolower(scheme) {
	case "mailto", "news", "file":
		return true
	}

	return false
}

// localFileURI turns a base that is no URI into a file:// URI as
// UriResolver::resolve does.
func localFileURI(base string) string {
	if fi, err := os.Stat(base); err == nil {
		real, _ := php.Realpath(base) // false concatenates as ""
		if fi.Mode().IsRegular() {
			return "file://" + real
		}
		if fi.IsDir() {
			return "file://" + real + "/"
		}
	}
	cwd, _ := php.Getcwd() // false concatenates as ""

	return "file://" + cwd + "/" + base
}

var (
	dotSlashes    = php.MustCompile(`|((?<!\.)\./)*|`)
	doubleSlashes = php.MustCompile(`|//|`)
)

// combineRelativePathWithBasePath ports
// UriResolver::combineRelativePathWithBasePath.
func combineRelativePathWithBasePath(relativePath, basePath string) string {
	relativePath, _, _ = dotSlashes.Replace(relativePath, "", -1)
	relativePath, _, _ = doubleSlashes.Replace(relativePath, "/", -1)
	if !php.Truthy(relativePath) {
		return basePath
	}
	if relativePath[0] == '/' {
		return relativePath
	}
	if !php.Truthy(basePath) {
		fail("Unable to resolve URI '" + relativePath + "' from base '" + basePath + "'")
	}

	dirname := basePath
	if basePath[len(basePath)-1] != '/' {
		dirname = php.Dirname(basePath)
	}
	combined := php.RtrimSet(dirname, "/") + "/" + php.LtrimSet(relativePath, "/")
	collapsed := make([]string, 0, strings.Count(combined, "/")+1)
	for segment := range strings.SplitSeq(combined, "/") {
		if segment == ".." {
			if len(collapsed) > 0 && (len(collapsed) != 1 || collapsed[0] != "") {
				collapsed = collapsed[:len(collapsed)-1]
			}
		} else {
			collapsed = append(collapsed, segment)
		}
	}

	return strings.Join(collapsed, "/")
}

// pointer is JsonSchema\Entity\JsonPointer built from a string.
type pointer struct {
	filename string
	paths    []string
}

// parsePointer ports JsonPointer::__construct.
func parsePointer(value string) pointer {
	filename, fragment, ok := strings.Cut(value, "#")
	p := pointer{filename: filename}
	if ok {
		for part := range strings.SplitSeq(php.TrimSet(fragment, "/"), "/") {
			if part = decodePointerPath(part); part != "" {
				p.paths = append(p.paths, part)
			}
		}
	}

	return p
}

var (
	pointerDecoder = strings.NewReplacer("~1", "/", "~0", "~", "%25", "%")
	pointerEncoder = strings.NewReplacer("/", "~1", "~", "~0", "%", "%25")
)

func decodePointerPath(p string) string {
	if !strings.ContainsAny(p, "~%") {
		return p
	}

	return pointerDecoder.Replace(p)
}

// pathString ports JsonPointer::getPropertyPathAsString.
func (p pointer) pathString() string { return encodePointerPaths(p.paths) }

func encodePointerPaths(paths []string) string {
	var b strings.Builder
	b.WriteString("#/")
	for i, s := range paths {
		if i > 0 {
			b.WriteByte('/')
		}
		_, _ = pointerEncoder.WriteString(&b, s)
	}

	return php.RtrimSet(b.String(), "/")
}

// String ports JsonPointer::__toString.
func (p pointer) String() string { return p.filename + p.pathString() }

// embedded holds Composer's own schemas as SchemaStorage stores them after
// retrieving them by their res URI (decoded, $id set, $refs expanded). They
// are never modified afterwards, so validators share them. (A sync.Once
// rather than a sync.OnceValue initializer, which would be an
// initialization cycle through addSchema.)
var embedded struct {
	once    sync.Once
	schemas map[string]any
}

func embeddedSchemas() map[string]any {
	embedded.once.Do(func() { embedded.schemas = buildEmbedded() })

	return embedded.schemas
}

func buildEmbedded() map[string]any {
	m := make(map[string]any, 3)
	for _, uri := range []string{res.ComposerSchemaURI, res.LockSchemaURI, res.RepositorySchemaURI} {
		text, _ := res.Lookup(uri)
		v := &Validator{
			retrieve:   func(string) (string, error) { return text, nil },
			schemas:    map[string]any{},
			anchors:    map[string]*php.Object{},
			loaded:     map[string]any{},
			noEmbedded: true,
		}
		v.addSchema(uri, nil, true)
		if len(v.schemas) == 1 && len(v.anchors) == 0 {
			m[uri] = v.schemas[uri]
		}
	}

	return m
}

// embeddedFor returns the shared, prepared copy of Composer's schema at uri
// when the retriever serves the embedded text for it.
func (v *Validator) embeddedFor(uri string) (any, bool) {
	text, ok := res.Lookup(uri)
	if !ok || v.retrieve == nil || v.noEmbedded {
		return nil, false
	}
	got, err := v.retrieve(uri)
	if err != nil || got != text {
		return nil, false
	}
	s, ok := embeddedSchemas()[uri]

	return s, ok
}
