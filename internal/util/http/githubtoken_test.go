// Ports tests/Composer/Test/Util/Http/CurlDownloaderTest.php (the retry
// without the token GitHub refused, and idempotent requests).

package http

import (
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stubbedev/maestro/internal/console"
	"github.com/stubbedev/maestro/internal/io"
	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/util"
)

const forbiddenClassicToken = "{\"message\":\"`acme` forbids access via a personal access token (classic). Please use a GitHub App, OAuth App, or a personal access token with fine-grained permissions.\",\"documentation_url\":\"https://docs.github.com/rest/repos/contents#download-a-repository-archive-zip\",\"status\":\"403\"}"

func newGitHubCurlDownloader(t *testing.T, ioi io.IO, gitHubDomains ...string) *CurlDownloader {
	t.Helper()

	c, _ := newTestCurlDownloader(t, ioi)
	domains := php.NewArray()
	for _, d := range gitHubDomains {
		domains.Append(d)
	}
	c.config.(*fakeConfig).values["github-domains"] = domains

	return c
}

func authenticatedFakeIO() *fakeIO {
	fio := newFakeIO()
	fio.hasAuth = func(string) bool { return true }

	return fio
}

func gitHubJob(authRetries int) *curlJob {
	job := retryJob(0, "github.com")
	job.attributes.authRetries = authRetries
	job.authenticated = true

	return job
}

func TestCurlDownloader_IdempotentNonGetRequestsAreRetried(t *testing.T) {
	job := retryJob(0, "example.org")
	job.options = php.ArrayOf("http", php.ArrayOf("method", "POST"))
	job.attributes.idempotent = true

	if retry, delay := decideRetry(t, job, retryResponse(429, "Retry-After: 5")); !retry || delay == nil || *delay != 5*time.Second {
		t.Fatalf("got %v %v", retry, delay)
	}
	if !isRetryableMethod(job) {
		t.Fatal("an idempotent POST must be retryable")
	}
}

func TestCurlDownloader_IdempotentOptionIsReadIntoTheAttributes(t *testing.T) {
	server := createLocalServer(t)
	c, _ := newTestCurlDownloader(t, nil)
	download(t, c, func(error) {}, "http://"+server.Addr().String()+"/", php.ArrayOf("idempotent", true, "http", php.ArrayOf("method", "POST")))

	c.mu.Lock()
	defer c.mu.Unlock()
	for id, job := range c.jobs {
		if !job.attributes.idempotent || job.options.Has("idempotent") {
			t.Errorf("job %d: idempotent %v, options %s", id, job.attributes.idempotent, jsonOf(t, job.options))
		}
		c.abortRequest(id)
	}
}

func TestCurlDownloader_TokenWhichGitHubRefusedIsNotSentAgain(t *testing.T) {
	c := newGitHubCurlDownloader(t, authenticatedFakeIO(), "github.com")
	response := NewResponse("https://example.org/packages.json", 403, []string{"HTTP/1.1 403 Status", "content-type: application/json"}, forbiddenClassicToken)

	if !c.isRetryWithoutAuthNeeded(gitHubJob(0), response) {
		t.Fatal("a refused token must be left out of a retry")
	}
}

func TestCurlDownloader_TokenIsKeptWhenGitHubAsksToFixIt(t *testing.T) {
	c := newGitHubCurlDownloader(t, authenticatedFakeIO(), "github.com")

	for name, headers := range map[string][]string{
		"rate limit":           {"X-RateLimit-Remaining: 0"},
		"secondary rate limit": {"X-RateLimit-Remaining: 4987", "Retry-After: 60"},
		"SSO":                  {"X-GitHub-SSO: required; url=https://github.com/orgs/acme/sso?authorization_request=abc"},
	} {
		if c.isRetryWithoutAuthNeeded(gitHubJob(0), retryResponse(403, headers...)) {
			t.Errorf("%s: the token must be kept", name)
		}
	}
}

func TestCurlDownloader_RequestIsRetriedWithoutTheTokenOnlyOnce(t *testing.T) {
	c := newGitHubCurlDownloader(t, authenticatedFakeIO(), "github.com")
	response := NewResponse("https://example.org/packages.json", 403, []string{"HTTP/1.1 403 Status"}, forbiddenClassicToken)

	job := gitHubJob(1)
	job.authenticated = false
	job.attributes.authFailure = response
	if c.isRetryWithoutAuthNeeded(job, response) {
		t.Error("a request already sent without the token must not be retried without it")
	}

	if c.isRetryWithoutAuthNeeded(gitHubJob(1), response) {
		t.Error("a request whose token was already tried again must not be retried without it")
	}
}

func TestCurlDownloader_RequestWhichCarriedNoCredentialsIsNotRetriedWithoutThem(t *testing.T) {
	b, err := io.NewBufferIO("", console.VerbosityNormal, nil)
	if err != nil {
		t.Fatal(err)
	}
	password := "x-oauth-basic"
	b.SetAuthentication("github.com", "abc", &password)
	c := newGitHubCurlDownloader(t, b, "github.com")
	attributes := curlAttributes{retryAuthFailure: true}

	_, _, _, apiAuthenticated, err := c.buildTransfer("github.com", "https://api.github.com/repos/acme/sdk/zipball/abc", php.NewArray(), attributes, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, archiveAuthenticated, err := c.buildTransfer("github.com", "https://github.com/acme/sdk/archive/abc.zip", php.NewArray(), attributes, nil)
	if err != nil {
		t.Fatal(err)
	}

	if !apiAuthenticated || archiveAuthenticated {
		t.Fatalf("API request authenticated %v, archive request authenticated %v", apiAuthenticated, archiveAuthenticated)
	}
}

func TestCurlDownloader_RequestRetriedWithoutTheTokenIsSentWithoutCredentials(t *testing.T) {
	b, err := io.NewBufferIO("", console.VerbosityNormal, nil)
	if err != nil {
		t.Fatal(err)
	}
	password := "x-oauth-basic"
	b.SetAuthentication("github.com", "abc", &password)
	c := newGitHubCurlDownloader(t, b, "github.com")
	attributes := curlAttributes{retryAuthFailure: true, authRetries: 1, authFailure: retryResponse(403)}

	req, _, _, authenticated, err := c.buildTransfer("github.com", "https://api.github.com/repos/acme/sdk/zipball/abc", php.NewArray(), attributes, nil)
	if err != nil {
		t.Fatal(err)
	}

	if authenticated || slices.ContainsFunc(req.headers, func(h string) bool { return strings.HasPrefix(strings.ToLower(h), "authorization:") }) {
		t.Fatalf("authenticated %v, headers %q", authenticated, req.headers)
	}
}

func TestCurlDownloader_RefusedTokenIsForgottenWhenARedirectLeavesTheOrigin(t *testing.T) {
	first, second := createLocalServer(t), createLocalServer(t)
	origin := first.Addr().String()
	c := newGitHubCurlDownloader(t, nil, origin)
	failure := retryResponse(403)

	job := retryJob(0, origin)
	job.attributes.authFailure = failure

	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.restartJob(job, "http://"+origin+"/repos/acme/sdk/zipball/abc", job.attributes); err != nil {
		t.Fatal(err)
	}
	sameOrigin := c.jobs[job.id].attributes.authFailure
	c.abortRequest(job.id)

	if err := c.restartJob(job, "http://"+second.Addr().String()+"/acme/sdk/legacy.zip/abc", job.attributes); err != nil {
		t.Fatal(err)
	}
	otherOrigin := c.jobs[job.id].attributes.authFailure
	c.abortRequest(job.id)

	if sameOrigin != failure || otherOrigin != nil {
		t.Fatalf("same origin %v, other origin %v", sameOrigin, otherOrigin)
	}
}

func TestCurlDownloader_ReasonWhyGitHubRefusedTheTokenIsReportedWhenTheRequestFailsWithoutItToo(t *testing.T) {
	fio := authenticatedFakeIO()
	c := newGitHubCurlDownloader(t, fio, "github.com")
	c.authHelper.newGitHub = func() *GitHub {
		return NewGitHub(fio, c.config, &noProcess{}, NewHttpDownloaderMockGetter())
	}

	job := gitHubJob(1)
	job.url = "https://api.github.com/repos/acme/sdk/zipball/abc"
	job.attributes.authFailure = NewResponse(job.url, 403, []string{"HTTP/1.1 403 Status", "content-type: application/json"}, forbiddenClassicToken)

	c.mu.Lock()
	_, err := c.isAuthenticatedRetryNeeded(job, retryResponse(404))
	c.mu.Unlock()

	if te, ok := errors.AsType[*util.TransportError](err); !ok || !strings.Contains(te.Message, "`acme` forbids access via a personal access token (classic).") {
		t.Fatalf("got %v", err)
	}
}

type pendingRequest struct {
	conn    net.Conn
	request string
}

// serveRequests answers the requests which were received in full, and
// closes their connection; clients are the connections still sending
// their request.
func serveRequests(t *testing.T, server net.Listener, clients *[]*pendingRequest, respond func(request string) string) {
	t.Helper()

	for client := acceptClient(t, server); client != nil; client = acceptClient(t, server) {
		*clients = append(*clients, &pendingRequest{conn: client})
	}

	buf := make([]byte, 8192)
	*clients = slices.DeleteFunc(*clients, func(p *pendingRequest) bool {
		if err := p.conn.SetReadDeadline(time.Now().Add(time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		n, _ := p.conn.Read(buf)
		p.request += string(buf[:n])
		if !strings.Contains(p.request, "\r\n\r\n") {
			return false
		}
		if _, err := p.conn.Write([]byte(respond(p.request))); err != nil {
			t.Fatal(err)
		}
		_ = p.conn.Close()

		return true
	})
}

func hasAuthorization(request string) bool {
	return strings.Contains(strings.ToLower(request), "\r\nauthorization:")
}

func gitHubTokenServer(t *testing.T) (net.Listener, string, *CurlDownloader) {
	t.Helper()

	server := createLocalServer(t)
	origin := server.Addr().String()
	b, err := io.NewBufferIO("", console.VerbosityNormal, nil)
	if err != nil {
		t.Fatal(err)
	}
	password := "x-oauth-basic"
	b.SetAuthentication(origin, "abc", &password)

	return server, origin, newGitHubCurlDownloader(t, b, origin)
}

const (
	emptyOK        = "HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: 0\r\n\r\n"
	emptyNotFound  = "HTTP/1.1 404 Not Found\r\nConnection: close\r\nContent-Length: 0\r\n\r\n"
	emptyForbidden = "HTTP/1.1 403 Forbidden\r\nConnection: close\r\nContent-Length: 0\r\n\r\n"
)

func TestCurlDownloader_RefusedTokenIsNotSentAgainWhenTheRequestFailsWithoutItToo(t *testing.T) {
	server, origin, c := gitHubTokenServer(t)

	var errs []error
	if _, err := c.Download(func(*Response) {}, func(e error) { errs = append(errs, e) }, origin, "http://"+origin+"/api/v3/repos/acme/sdk/zipball/abc", php.NewArray(), ""); err != nil {
		t.Fatal(err)
	}

	var authenticated []bool
	var clients []*pendingRequest
	tickUntil(t, c, func() bool {
		serveRequests(t, server, &clients, func(request string) string {
			authenticated = append(authenticated, hasAuthorization(request))
			if hasAuthorization(request) {
				return "HTTP/1.1 403 Forbidden\r\nConnection: close\r\nContent-Type: application/json\r\nContent-Length: " + strconv.Itoa(len(forbiddenClassicToken)) + "\r\n\r\n" + forbiddenClassicToken
			}

			return emptyNotFound
		})

		return len(errs) > 0
	})

	if !slices.Equal(authenticated, []bool{true, false}) {
		t.Errorf("requests authenticated: %v", authenticated)
	}
	if !strings.Contains(errs[0].Error(), "`acme` forbids access via a personal access token (classic).") {
		t.Errorf("got %v", errs[0])
	}
}

func TestCurlDownloader_TokenRefusedForAnOwnerIsLeftOutOfLaterRequestsForThatOwner(t *testing.T) {
	server, origin, c := gitHubTokenServer(t)

	var requests []string
	var clients []*pendingRequest
	done := 0
	for i, repo := range []string{"acme/public", "acme/other-public", "acme/private", "other/public"} {
		if _, err := c.Download(func(*Response) { done++ }, func(e error) { t.Fatal(e) }, origin, "http://"+origin+"/api/v3/repos/"+repo+"/zipball/abc", php.NewArray(), ""); err != nil {
			t.Fatal(err)
		}

		tickUntil(t, c, func() bool {
			serveRequests(t, server, &clients, func(request string) string {
				authenticated := hasAuthorization(request)
				private := strings.Contains(request, "/private/")
				entry := strings.Split(request, "/")[5]
				if authenticated {
					entry += " with token"
				}
				requests = append(requests, entry)
				if authenticated != private && strings.Contains(request, "/acme/") {
					if private {
						return emptyNotFound
					}

					return emptyForbidden
				}

				return emptyOK
			})

			return done > i
		})
	}

	if want := []string{"public with token", "public", "other-public", "private", "private with token", "public with token"}; !slices.Equal(requests, want) {
		t.Fatalf("requests %q, want %q", requests, want)
	}
}

func TestCurlDownloader_MissingFileInARepositoryKnownToBePublicIsNotReportedAsARefusedToken(t *testing.T) {
	server, origin, c := gitHubTokenServer(t)

	var requests []bool
	var results []int
	var clients []*pendingRequest
	for i, path := range []string{"", "/contents/composer.json?ref=abc"} {
		if _, err := c.Download(func(*Response) { results = append(results, 200) }, func(e error) {
			te, _ := errors.AsType[*util.TransportError](e)
			if te == nil {
				t.Fatal(e)
			}
			results = append(results, te.Code)
		}, origin, "http://"+origin+"/api/v3/repos/acme/sdk"+path, php.NewArray(), ""); err != nil {
			t.Fatal(err)
		}

		tickUntil(t, c, func() bool {
			serveRequests(t, server, &clients, func(request string) string {
				authenticated := hasAuthorization(request)
				requests = append(requests, authenticated)
				if authenticated {
					return emptyForbidden
				}
				if strings.Contains(request, "/contents/") {
					return emptyNotFound
				}

				return emptyOK
			})

			return len(results) > i
		})
	}

	if !slices.Equal(requests, []bool{true, false, false}) {
		t.Errorf("requests authenticated: %v", requests)
	}
	if !slices.Equal(results, []int{200, 404}) {
		t.Errorf("results %v", results)
	}
}
