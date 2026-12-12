// Ports src/Composer/Util/AuthHelper.php.

package http

import (
	"encoding/base64"
	"strconv"
	"strings"
	"sync"

	"github.com/stubbedev/maestro/internal/io"
	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/util"
)

// StoreAuth is the $storeAuth value of AuthHelper: false, true or
// 'prompt'.
type StoreAuth int

// The StoreAuth values.
const (
	StoreAuthNo StoreAuth = iota
	StoreAuthYes
	StoreAuthPrompt
)

// storeAuthOf converts the store-auths config value.
func storeAuthOf(v any) StoreAuth {
	switch v {
	case true:
		return StoreAuthYes
	case "prompt":
		return StoreAuthPrompt
	}

	return StoreAuthNo
}

// AuthResult is promptAuthIfNeeded()'s ['retry' => ..., 'storeAuth' =>
// ...].
type AuthResult struct {
	Retry     bool
	StoreAuth StoreAuth
}

// AuthHelper ports Composer\Util\AuthHelper: adding credentials to
// requests and asking for them when a server refuses one.
type AuthHelper struct {
	io     io.IO
	config Config
	rt     Runtime

	mu                             sync.Mutex
	displayedOriginAuthentications map[string]string
	warnedInvalidCustomHeaders     map[string]bool
	bitbucketRetry                 map[string]bool
	// newGitHub & co create the utilities promptAuthIfNeeded uses; tests
	// replace them.
	newGitHub    func() *GitHub
	newGitLab    func() *GitLab
	newBitbucket func() *Bitbucket
}

// NewAuthHelper is new AuthHelper($io, $config).
func NewAuthHelper(ioi io.IO, config Config) *AuthHelper {
	h := &AuthHelper{io: ioi, config: config}
	h.newGitHub = func() *GitHub {
		g := NewGitHub(ioi, config, nil, nil)
		g.http = lazyGetter(ioi, config, nil, h.rt)

		return g
	}
	h.newGitLab = func() *GitLab {
		g := NewGitLab(ioi, config, nil, nil)
		g.http = lazyGetter(ioi, config, nil, h.rt)

		return g
	}
	h.newBitbucket = func() *Bitbucket {
		b := NewBitbucket(ioi, config, nil, nil, 0)
		b.http = lazyGetter(ioi, config, nil, h.rt)

		return b
	}

	return h
}

// StoreAuth is storeAuth($origin, $storeAuth): save the origin's
// credentials as http-basic in the auth config, asking first for 'prompt'.
func (h *AuthHelper) StoreAuth(origin string, storeAuth StoreAuth) error {
	configSource := h.config.AuthConfigSource()

	var store ConfigSource

	switch storeAuth {
	case StoreAuthYes:
		store = configSource
	case StoreAuthPrompt:
		answer, err := h.io.AskAndValidate(
			"Do you want to store credentials for "+origin+" in "+configSource.Name()+" ? [Yn] ",
			func(value any) (any, error) {
				input := php.Strtolower(php.SubstrLen(php.Trim(php.ToString(value)), 0, 1))
				if input == "y" || input == "n" {
					return input, nil
				}

				return nil, &util.RuntimeError{Message: "Please answer (y)es or (n)o"}
			},
			0,
			"y",
		)
		if err != nil {
			return err
		}

		if answer == "y" {
			store = configSource
		}
	}

	if store != nil {
		return store.AddConfigSetting("http-basic."+origin, authArray(h.io.Authentication(origin)))
	}

	return nil
}

// PromptAuthIfNeeded is promptAuthIfNeeded($url, $origin, $statusCode,
// $reason, $headers, $retryCount, $responseBody): after a 401/403 (or a
// GitLab/Bitbucket login page), get credentials for origin and say whether
// to retry. reason and responseBody "" are null.
func (h *AuthHelper) PromptAuthIfNeeded(url, origin string, statusCode int, reason string, headers []string, retryCount int, responseBody string) (AuthResult, error) {
	storeAuth := StoreAuthNo

	switch {
	case configHas(h.config, "github-domains", origin):
		// if two or more requests are started together for the same GitHub
		// origin, the first one will prompt for and store a token; the
		// others retry with that token before prompting again
		if h.io.HasAuthentication(origin) && retryCount == 0 {
			return AuthResult{Retry: true}, nil
		}

		gitHubUtil := h.newGitHub()
		message := "\n"
		rateLimited := gitHubUtil.IsRateLimited(headers)

		if gitHubUtil.RequiresSSO(headers) {
			ssoURL, _ := gitHubUtil.SSOURL(headers)
			message = "GitHub API token requires SSO authorization. Authorize this token at " + util.SanitizeURL(ssoURL) + "\n"
			h.io.WriteError(message, true, io.Normal)

			if !h.io.IsInteractive() {
				return AuthResult{}, util.NewTransportError("Could not authenticate against "+origin, 403)
			}

			if _, err := h.io.Ask("After authorizing your token, confirm that you would like to retry the request", nil); err != nil {
				return AuthResult{}, err
			}

			return AuthResult{Retry: true, StoreAuth: storeAuth}, nil
		}

		if rateLimited {
			rateLimit := gitHubUtil.RateLimit(headers)

			advice := "Create a GitHub OAuth token to go over the API rate limit."
			if h.io.HasAuthentication(origin) {
				advice = "Review your configured GitHub OAuth token or enter a new one to go over the API rate limit."
			}

			message = "GitHub API limit (" + strconv.Itoa(rateLimit.Limit) + " calls/hr) is exhausted, could not fetch " + util.SanitizeURL(url) + ". " + advice + " You can also wait until " + rateLimit.Reset + " for the rate limit to reset.\n"
		} else {
			// Try to extract a more specific error message from GitHub's API
			// response.
			apiMessage, hasAPIMessage := "", false

			if responseBody != "" {
				decoded, _ := php.JSONDecode(responseBody, true)
				if a, ok := decoded.(*php.Array); ok {
					apiMessage, hasAPIMessage = a.At("message").(string)
				}
			}

			if hasAPIMessage {
				message += "Could not fetch " + util.SanitizeURL(url) + ": " + apiMessage
			} else {
				message += "Could not fetch " + util.SanitizeURL(url) + ", please "
				if h.io.HasAuthentication(origin) {
					message += "review your configured GitHub OAuth token or enter a new one to access private repos"
				} else {
					message += "create a GitHub OAuth token to access private repos"
				}
			}
		}

		if !gitHubUtil.AuthorizeOAuth(origin) {
			if !h.io.IsInteractive() {
				return AuthResult{}, util.NewTransportError("Could not authenticate against "+origin+": "+php.Trim(message), 401)
			}

			ok, err := gitHubUtil.AuthorizeOAuthInteractively(origin, message)
			if err != nil {
				return AuthResult{}, err
			}
			if !ok {
				return AuthResult{}, util.NewTransportError("Could not authenticate against "+origin, 401)
			}
		}

	case configHas(h.config, "gitlab-domains", origin):
		purpose := "to go over the API rate limit"
		if statusCode == 401 {
			purpose = "to access private repos"
		}

		message := "\nCould not fetch " + util.SanitizeURL(url) + ", enter your " + origin + " credentials " + purpose
		gitLabUtil := h.newGitLab()

		var auth *io.Authentication

		if h.io.HasAuthentication(origin) {
			a := h.io.Authentication(origin)
			auth = &a

			// a job token cannot be renewed, so abort before GitLab's
			// authorizeOAuth swaps the slots
			switch authString(a.Password) {
			case "gitlab-ci-token", "private-token", "oauth2":
				if a.Password != nil {
					return AuthResult{}, util.NewTransportError("Invalid credentials for '"+util.SanitizeURL(url)+"', aborting.", statusCode)
				}
			}

			if authString(a.Username) == "gitlab-ci-token" {
				return AuthResult{}, util.NewTransportError("Invalid credentials for '"+util.SanitizeURL(url)+"', aborting.", statusCode)
			}
		}

		if !gitLabUtil.AuthorizeOAuth(origin) {
			ok := false
			if h.io.IsInteractive() {
				var err error
				if ok, err = gitLabUtil.AuthorizeOAuthInteractively(util.URLScheme(url), origin, message); err != nil {
					return AuthResult{}, err
				}
			}

			if !ok {
				return AuthResult{}, util.NewTransportError("Could not authenticate against "+origin, 401)
			}
		}

		if auth != nil && h.io.HasAuthentication(origin) && sameAuthentication(*auth, h.io.Authentication(origin)) {
			return AuthResult{}, util.NewTransportError("Invalid credentials for '"+util.SanitizeURL(url)+"', aborting.", statusCode)
		}

	case origin == "bitbucket.org" || origin == "api.bitbucket.org":
		askForOAuthToken := true
		origin = "bitbucket.org"

		if h.io.HasAuthentication(origin) {
			auth := h.io.Authentication(origin)

			switch {
			case authString(auth.Username) != "x-token-auth":
				accessToken, err := h.newBitbucket().RequestToken(origin, authString(auth.Username), authString(auth.Password))
				if err != nil {
					return AuthResult{}, err
				}

				if php.Truthy(accessToken) {
					h.io.SetAuthentication(origin, "x-token-auth", &accessToken)
					askForOAuthToken = false
				}
			case !h.bitbucketRetried(url):
				// when multiple requests fire at the same time, they all fail
				// and the first one resets the token above; the others reach
				// this path and retry once instead of failing
				askForOAuthToken = false
			default:
				return AuthResult{}, util.NewTransportError("Could not authenticate against "+origin, 401)
			}
		}

		if askForOAuthToken {
			purpose := "go over the API rate limit"
			if statusCode == 401 || statusCode == 403 {
				purpose = "access private repos"
			}

			message := "\nCould not fetch " + util.SanitizeURL(url) + ", please create a bitbucket OAuth token to " + purpose
			bitBucketUtil := h.newBitbucket()

			if !bitBucketUtil.AuthorizeOAuth(origin) {
				ok := false
				if h.io.IsInteractive() {
					var err error
					if ok, err = bitBucketUtil.AuthorizeOAuthInteractively(origin, message); err != nil {
						return AuthResult{}, err
					}
				}

				if !ok {
					return AuthResult{}, util.NewTransportError("Could not authenticate against "+origin, 401)
				}
			}
		}

	default:
		// 404s are only handled for github
		if statusCode == 404 {
			return AuthResult{}, nil
		}

		// fail if the console is not interactive
		if !h.io.IsInteractive() {
			var message string

			switch statusCode {
			case 401:
				message = "The '" + util.SanitizeURL(url) + "' URL required authentication (HTTP 401).\nYou must be using the interactive console to authenticate"
			case 403:
				message = "The '" + util.SanitizeURL(url) + "' URL could not be accessed (HTTP 403): " + reason
			default:
				message = "Unknown error code '" + strconv.Itoa(statusCode) + "', reason: " + reason
			}

			return AuthResult{}, util.NewTransportError(message, statusCode)
		}

		// fail if we already have auth
		if h.io.HasAuthentication(origin) {
			// if two or more requests are started together for the same
			// host, and the first received authentication already, the
			// others retry before failing
			if retryCount == 0 {
				return AuthResult{Retry: true}, nil
			}

			return AuthResult{}, util.NewTransportError("Invalid credentials (HTTP "+strconv.Itoa(statusCode)+") for '"+util.SanitizeURL(url)+"', aborting.", statusCode)
		}

		h.io.WriteError("    Authentication required (<info>"+origin+"</info>):", true, io.Normal)

		username, err := h.io.Ask("      Username: ", nil)
		if err != nil {
			return AuthResult{}, err
		}

		password, err := h.io.AskAndHideAnswer("      Password: ")
		if err != nil {
			return AuthResult{}, err
		}

		var pass *string
		if password != nil {
			pass = new(php.ToString(password))
		}

		h.io.SetAuthentication(origin, php.ToString(username), pass)
		storeAuth = storeAuthOf(h.config.Get("store-auths"))
	}

	return AuthResult{Retry: true, StoreAuth: storeAuth}, nil
}

// bitbucketRetried marks url as retried once and reports whether it
// already was.
func (h *AuthHelper) bitbucketRetried(url string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.bitbucketRetry[url] {
		return true
	}

	if h.bitbucketRetry == nil {
		h.bitbucketRetry = map[string]bool{}
	}

	h.bitbucketRetry[url] = true

	return false
}

// AddAuthenticationHeader is the deprecated addAuthenticationHeader($headers,
// $origin, $url).
func (h *AuthHelper) AddAuthenticationHeader(headers []string, origin, url string) []string {
	util.TriggerDeprecation("AuthHelper::addAuthenticationHeader is deprecated since Composer 2.9 use addAuthenticationOptions instead.")

	options := h.AddAuthenticationOptions(php.ArrayOf("http", php.ArrayOf("header", php.StringList(headers))), origin, url)

	return headerList(options)
}

// Infallible: the pattern does bounded work per start position, so Preg
// cannot throw on it and its call sites ignore the error.
var (
	gitHubAPIRegex                 = php.MustCompile(`{^https?://api\.github\.com/}`)
	gitLabComposerRegistryURLRegex = php.MustCompile(`{/api/v4/(?:group/[^/]+/-|projects/[^/]+)/packages/composer(?:/|$)}i`)
	headerLineBreakRegex           = php.MustCompile(`{\r?\n}`)
	credentialHeaderRegex          = php.MustCompile(`{^\s*(?:authorization|cookie)\s*:}i`)
)

func StripCredentialHeadersOnRedirect(options *php.Array, fromURL, toURL string) *php.Array {
	headers, ok := path(options, "http", "header")
	if !ok {
		return options
	}

	if from, fromOK := util.URLOrigin(fromURL); fromOK {
		if to, toOK := util.URLOrigin(toURL); toOK && from == to {
			return options
		}
	}

	var lines []any
	switch h := headers.(type) {
	case string:
		split, _ := headerLineBreakRegex.Split(h, -1, 0)
		for _, line := range split {
			lines = append(lines, line)
		}
	case *php.Array:
		lines = h.Values()
	default:
		lines = []any{h}
	}

	kept := php.NewArray()
	for _, line := range lines {
		if s, isString := line.(string); isString {
			if credential, _ := credentialHeaderRegex.IsMatch(s); credential {
				continue
			}
		}

		kept.Append(line)
	}

	options = options.Clone()
	HTTPOptions(options).Set("header", kept)

	return options
}

// gitLabCIJobTokenMarker is the username naming a credential a GitLab CI job
// token.
const gitLabCIJobTokenMarker = "gitlab-ci-token" //nolint:gosec // a credential marker, not a credential

// AddAuthenticationOptions is addAuthenticationOptions($options, $origin,
// $url): a copy of options with the origin's credentials added as headers
// (or ssl options for client certificates).
func (h *AuthHelper) AddAuthenticationOptions(options *php.Array, origin, url string) *php.Array {
	return h.addAuthenticationOptions(options.Clone(), origin, url, true)
}

// addAuthenticationOptions is AddAuthenticationOptions modifying options,
// which the caller owns.
func (h *AuthHelper) addAuthenticationOptions(options *php.Array, origin, url string, announce bool) *php.Array {
	httpOptions := HTTPOptions(options)

	headerLines, isArray := httpOptions.At("header").(*php.Array)
	if !isArray {
		existing := httpOptions.At("header")
		headerLines = php.NewArray()

		if existing != nil {
			headerLines.Append(existing)
		}

		httpOptions.Set("header", headerLines)
	}

	authOrigin, found := FindAuthOrigin(h.io, origin)
	if !found {
		return options
	}

	message := h.applyAuthentication(options, headerLines, authOrigin, url, h.io.Authentication(authOrigin))
	if announce && message != "" && h.markDisplayed(authOrigin, message) {
		h.io.WriteError(message, true, io.Debug)
	}

	return options
}

// applyAuthentication ports applyAuthentication: the origin's credentials
// added to options, and the message describing them ("" when none were
// added).
func (h *AuthHelper) applyAuthentication(options, headerLines *php.Array, origin, url string, auth io.Authentication) string {
	username, password := authString(auth.Username), authString(auth.Password)

	switch {
	case password == "bearer":
		headerLines.Append("Authorization: Bearer " + username)

		return "Using Bearer token authentication"
	case password == "custom-headers":
		// Handle custom HTTP headers from auth.json
		return h.addCustomHeaders(headerLines, origin, auth.Username)
	case origin == "github.com" && password == "x-oauth-basic": //nolint:gosec // a credential marker, not a credential
		// only add the access_token if it is actually a github API URL
		if ok, _ := gitHubAPIRegex.IsMatch(url); !ok {
			return ""
		}
		headerLines.Append("Authorization: token " + username)

		return "Using GitHub token authentication"
	case hasGitLabTokenMarker(username, password) && configHas(h.config, "gitlab-domains", origin):
		return addGitLabAuthentication(headerLines, url, username, password)
	case origin == "bitbucket.org" && url != BitbucketOAuth2AccessTokenURL && username == "x-token-auth":
		if IsPublicBitBucketDownload(url) {
			return ""
		}
		headerLines.Append("Authorization: Bearer " + password)

		return "Using Bitbucket OAuth token authentication"
	case username == "client-certificate":
		ssl, _ := options.At("ssl").(*php.Array)
		if ssl == nil {
			ssl = php.NewArray()
		}

		decoded, _ := php.JSONDecode(password, true)
		if cert, ok := decoded.(*php.Array); ok {
			ssl = php.ArrayMerge(ssl, cert)
		}

		options.Set("ssl", ssl)

		return "Using SSL client certificate"
	}

	headerLines.Append(basicAuthHeader(username, password))

	return `Using HTTP basic authentication with username "` + util.SanitizeUsername(username) + `"`
}

// basicAuthHeader is the Authorization header of HTTP basic authentication.
func basicAuthHeader(username, password string) string {
	return "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(username+":"+password))
}

// addCustomHeaders ports addCustomHeaders: what is not a list of header
// strings is ignored, with one warning per origin.
func (h *AuthHelper) addCustomHeaders(headerLines *php.Array, origin string, encodedHeaders *string) string {
	custom, valid := decodeCustomHeaders(encodedHeaders)
	if !valid {
		if h.markInvalidCustomHeadersWarned(origin) {
			h.io.WriteError("<warning>Ignoring custom-headers authentication for "+origin+" as it is not a list of header strings</warning>", true, io.Normal)
		}

		return ""
	}

	for _, header := range custom.All() {
		headerLines.Append(header)
	}

	return "Using custom HTTP headers for authentication"
}

// decodeCustomHeaders decodes a custom-headers credential, reporting
// whether it is an array of nothing but strings.
func decodeCustomHeaders(encoded *string) (*php.Array, bool) {
	if encoded == nil {
		return nil, false
	}

	decoded, _ := php.JSONDecode(*encoded, true)
	custom, ok := decoded.(*php.Array)
	if !ok {
		return nil, false
	}

	for _, header := range custom.All() {
		if _, isString := header.(string); !isString {
			return nil, false
		}
	}

	return custom, true
}

// hasGitLabTokenMarker ports hasGitLabTokenMarker.
func hasGitLabTokenMarker(username, password string) bool {
	return username == gitLabCIJobTokenMarker || password == gitLabCIJobTokenMarker || password == "oauth2" || password == "private-token"
}

// addGitLabAuthentication ports addGitLabAuthentication. Its caller has
// checked hasGitLabTokenMarker, so what is neither a job token nor an OAuth
// token is a private token.
func addGitLabAuthentication(headerLines *php.Array, url, username, password string) string {
	// the marker ends up in either slot depending on whether
	// GitLab.AuthorizeOAuth normalized the credentials
	if username == gitLabCIJobTokenMarker || password == gitLabCIJobTokenMarker {
		jobToken := password
		if password == gitLabCIJobTokenMarker {
			jobToken = username
		}

		if ok, _ := gitLabComposerRegistryURLRegex.IsMatch(util.URLPath(url)); ok {
			headerLines.Append(basicAuthHeader(gitLabCIJobTokenMarker, jobToken))

			return `Using HTTP basic authentication with username "` + gitLabCIJobTokenMarker + `"`
		}

		headerLines.Append("JOB-TOKEN: " + jobToken)

		return "Using GitLab CI job token authentication"
	}

	if password == "oauth2" {
		headerLines.Append("Authorization: Bearer " + username)

		return "Using GitLab OAuth token authentication"
	}

	headerLines.Append("PRIVATE-TOKEN: " + username)

	return "Using GitLab private token authentication"
}

// markInvalidCustomHeadersWarned records the warning about origin's custom
// headers and reports whether it is the first.
func (h *AuthHelper) markInvalidCustomHeadersWarned(origin string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.warnedInvalidCustomHeaders[origin] {
		return false
	}

	if h.warnedInvalidCustomHeaders == nil {
		h.warnedInvalidCustomHeaders = map[string]bool{}
	}

	h.warnedInvalidCustomHeaders[origin] = true

	return true
}

// markDisplayed records the authentication message shown for origin and
// reports whether it changed.
func (h *AuthHelper) markDisplayed(origin, message string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.displayedOriginAuthentications[origin] == message {
		return false
	}

	if h.displayedOriginAuthentications == nil {
		h.displayedOriginAuthentications = map[string]string{}
	}

	h.displayedOriginAuthentications[origin] = message

	return true
}

// FindAuthOrigin is AuthHelper::findAuthOrigin($io, $origin): the origin
// whose credentials apply (api.github.com and api.bitbucket.org fall back
// to their canonical hosts).
func FindAuthOrigin(ioi io.IO, origin string) (string, bool) {
	if ioi.HasAuthentication(origin) {
		return origin, true
	}

	if origin == "api.bitbucket.org" || origin == "api.github.com" {
		canonical := strings.ReplaceAll(origin, "api.", "")
		if ioi.HasAuthentication(canonical) {
			return canonical, true
		}
	}

	return "", false
}

// IsPublicBitBucketDownload is isPublicBitBucketDownload($url): Bitbucket
// downloads hosted elsewhere and /{user}/{repo}/downloads/ paths need no
// authentication.
func IsPublicBitBucketDownload(urlToBitBucketFile string) bool {
	if !strings.Contains(util.URLHost(urlToBitBucketFile), "bitbucket.org") {
		// Bitbucket downloads are hosted on amazonaws. We do not need to
		// authenticate there at all.
		return true
	}

	pathParts := strings.Split(util.URLPath(urlToBitBucketFile), "/")

	return len(pathParts) >= 4 && pathParts[3] == "downloads"
}
