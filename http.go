package qbittorrent

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"math/rand"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/autobrr/go-qbittorrent/errors"
	"github.com/avast/retry-go"
)

func (c *Client) getCtx(ctx context.Context, endpoint string, opts map[string]string) (*http.Response, error) {
	return c.getWithLostResponseCtx(ctx, endpoint, opts, nil)
}

func (c *Client) newGetRequest(ctx context.Context, endpoint string, opts map[string]string) (*http.Request, error) {
	reqUrl := c.buildUrl(endpoint, opts)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqUrl, nil)
	if err != nil {
		return nil, errors.Wrap(err, "could not build request")
	}

	if c.cfg.BasicUser != "" && c.cfg.BasicPass != "" {
		req.SetBasicAuth(c.cfg.BasicUser, c.cfg.BasicPass)
	}
	if c.usingAPIKeyAuth() {
		c.setAPIKeyAuthHeader(req)
	} else {
		cookieURL, _ := url.Parse(c.buildUrl("/", nil))
		if len(c.http.Jar.Cookies(cookieURL)) == 0 {
			if err := c.LoginCtx(ctx); err != nil {
				return nil, errors.Wrap(err, "qbit re-login failed")
			}
		}
	}

	return req, nil
}

// getWithLostResponseCtx works as getCtx. With afterLostResponse set, an
// attempt that the server can have answered is followed by one last attempt
// with those query parameters (see retryDo).
func (c *Client) getWithLostResponseCtx(ctx context.Context, endpoint string, opts, afterLostResponse map[string]string) (*http.Response, error) {
	req, err := c.newGetRequest(ctx, endpoint, opts)
	if err != nil {
		return nil, err
	}

	var lostResponseURL *url.URL
	if afterLostResponse != nil {
		lostResponseURL, _ = url.Parse(c.buildUrl(endpoint, afterLostResponse))
	}

	resp, err := c.retryDo(ctx, req, lostResponseURL)
	if err != nil {
		return nil, errors.Wrap(err, "error making get request: %v", req.URL)
	}

	return resp, nil
}

func (c *Client) postCtx(ctx context.Context, endpoint string, opts map[string]string) (*http.Response, error) {
	opts = normalizeAddOptions(endpoint, opts)
	// add optional parameters that the user wants
	form := url.Values{}
	for k, v := range opts {
		form.Add(k, v)
	}

	reqUrl := c.buildUrl(endpoint, nil)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqUrl, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, errors.Wrap(err, "could not build request")
	}

	if c.cfg.BasicUser != "" && c.cfg.BasicPass != "" {
		req.SetBasicAuth(c.cfg.BasicUser, c.cfg.BasicPass)
	}
	if c.usingAPIKeyAuth() {
		c.setAPIKeyAuthHeader(req)
	} else {
		cookieURL, _ := url.Parse(c.buildUrl("/", nil))
		if len(c.http.Jar.Cookies(cookieURL)) == 0 {
			if err := c.LoginCtx(ctx); err != nil {
				return nil, errors.Wrap(err, "qbit re-login failed")
			}
		}
	}

	// add the content-type so qbittorrent knows what to expect
	req.Header.Add("Content-Type", "application/x-www-form-urlencoded")

	// try request and if fail run 10 retries
	resp, err := c.retryDo(ctx, req, nil)
	if err != nil {
		return nil, errors.Wrap(err, "error making post request: %v", reqUrl)
	}

	return resp, nil
}

// postBasicCtx should only be used for auth/login because it skips session cookie checks.
func (c *Client) postBasicCtx(ctx context.Context, endpoint string, opts map[string]string) (*http.Response, error) {
	// add optional parameters that the user wants
	form := url.Values{}
	for k, v := range opts {
		form.Add(k, v)
	}

	reqUrl := c.buildUrl(endpoint, nil)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqUrl, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, errors.Wrap(err, "could not build request")
	}

	if c.cfg.BasicUser != "" && c.cfg.BasicPass != "" {
		req.SetBasicAuth(c.cfg.BasicUser, c.cfg.BasicPass)
	}

	c.setAPIKeyAuthHeader(req)

	// add the content-type so qbittorrent knows what to expect
	req.Header.Add("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, errors.Wrap(err, "error making post request: %v", reqUrl)
	}

	return resp, nil
}

func (c *Client) postFileCtx(ctx context.Context, endpoint string, fileName string, opts map[string]string) (*http.Response, error) {
	file, err := os.Open(fileName)
	if err != nil {
		return nil, errors.Wrap(err, "error opening file %v", fileName)
	}
	defer file.Close()

	return c.postReaderCtx(ctx, endpoint, file, opts)
}

func (c *Client) postMemoryCtx(ctx context.Context, endpoint string, buf []byte, opts map[string]string) (*http.Response, error) {
	return c.postReaderCtx(ctx, endpoint, bytes.NewReader(buf), opts)
}

// buildMultiFileForm creates a multipart form with multiple torrent files and options.
func buildMultiFileForm(files [][]byte, opts map[string]string) (*bytes.Buffer, string, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)

	for _, fileContent := range files {
		fw, err := writer.CreateFormFile("torrents", generateTorrentName())
		if err != nil {
			return nil, "", errors.Wrap(err, "error initializing file field")
		}
		if _, err := fw.Write(fileContent); err != nil {
			return nil, "", errors.Wrap(err, "error writing file contents")
		}
	}

	for key, val := range opts {
		if err := writer.WriteField(key, val); err != nil {
			return nil, "", errors.Wrap(err, "error writing field %v", key)
		}
	}

	contentType := writer.FormDataContentType()
	writer.Close()

	return &body, contentType, nil
}

// postMultiMemoryCtx sends multiple torrent files in a single multipart request.
// qBittorrent supports multiple "torrents" form fields in one request.
func (c *Client) postMultiMemoryCtx(ctx context.Context, endpoint string, files [][]byte, opts map[string]string) (*http.Response, error) {
	opts = normalizeAddOptions(endpoint, opts)
	body, contentType, err := buildMultiFileForm(files, opts)
	if err != nil {
		return nil, err
	}

	reqUrl := c.buildUrl(endpoint, nil)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqUrl, body)
	if err != nil {
		return nil, errors.Wrap(err, "error creating request")
	}

	if c.cfg.BasicUser != "" && c.cfg.BasicPass != "" {
		req.SetBasicAuth(c.cfg.BasicUser, c.cfg.BasicPass)
	}
	if c.usingAPIKeyAuth() {
		c.setAPIKeyAuthHeader(req)
	} else {
		cookieURL, _ := url.Parse(c.buildUrl("/", nil)) //nolint:errcheck // buildUrl returns valid URL
		if len(c.http.Jar.Cookies(cookieURL)) == 0 {
			if loginErr := c.LoginCtx(ctx); loginErr != nil {
				return nil, errors.Wrap(loginErr, "qbit re-login failed")
			}
		}
	}

	req.Header.Set("Content-Type", contentType)

	resp, err := c.retryDo(ctx, req, nil)
	if err != nil {
		return nil, errors.Wrap(err, "error making post multi-file request")
	}

	return resp, nil
}

func (c *Client) postReaderCtx(ctx context.Context, endpoint string, reader io.Reader, opts map[string]string) (*http.Response, error) {
	opts = normalizeAddOptions(endpoint, opts)
	// Buffer to store our request body as bytes
	var requestBody bytes.Buffer

	// Store a multipart writer
	multiPartWriter := multipart.NewWriter(&requestBody)
	torName := generateTorrentName()

	// Initialize file field
	fileWriter, err := multiPartWriter.CreateFormFile("torrents", torName)
	if err != nil {
		return nil, errors.Wrap(err, "error initializing file field")
	}

	// Copy the actual file content to the fields writer
	if _, err := io.Copy(fileWriter, reader); err != nil {
		return nil, errors.Wrap(err, "error copy file contents to writer")
	}

	// Populate other fields
	for key, val := range opts {
		fieldWriter, err := multiPartWriter.CreateFormField(key)
		if err != nil {
			return nil, errors.Wrap(err, "error creating form field %v with value %v", key, val)
		}

		if _, err := fieldWriter.Write([]byte(val)); err != nil {
			return nil, errors.Wrap(err, "error writing field %v with value %v", key, val)
		}
	}

	// Close multipart writer
	contentType := multiPartWriter.FormDataContentType()
	multiPartWriter.Close()

	reqUrl := c.buildUrl(endpoint, nil)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqUrl, &requestBody)
	if err != nil {
		return nil, errors.Wrap(err, "error creating request")
	}

	if c.cfg.BasicUser != "" && c.cfg.BasicPass != "" {
		req.SetBasicAuth(c.cfg.BasicUser, c.cfg.BasicPass)
	}
	if c.usingAPIKeyAuth() {
		c.setAPIKeyAuthHeader(req)
	} else {
		cookieURL, _ := url.Parse(c.buildUrl("/", nil))
		if len(c.http.Jar.Cookies(cookieURL)) == 0 {
			if err := c.LoginCtx(ctx); err != nil {
				return nil, errors.Wrap(err, "qbit re-login failed")
			}
		}
	}

	// Set correct content type
	req.Header.Set("Content-Type", contentType)

	resp, err := c.retryDo(ctx, req, nil)
	if err != nil {
		return nil, errors.Wrap(err, "error making post file request")
	}

	return resp, nil
}

// normalizeAddOptions sends matching seed-mode aliases for old and new servers.
func normalizeAddOptions(endpoint string, opts map[string]string) map[string]string {
	if endpoint != "torrents/add" {
		return opts
	}
	seedMode, ok := opts["seedMode"]
	if !ok {
		seedMode, ok = opts["skip_checking"]
	}
	if !ok {
		return opts
	}
	opts = maps.Clone(opts)
	opts["seedMode"] = seedMode
	opts["skip_checking"] = seedMode
	return opts
}

func generateTorrentName() string {
	// A simple string generator for supplying multipart form fields
	// Presently with the API this does not matter, but may be used for internal context
	// if it ever becomes a problem, feel no qualms about removing it.
	z := []byte{'Q', 'W', 'E', 'R', 'T', 'Y', 'U', 'I', 'O', 'P', 'A', 'S', 'D', 'F', 'G', 'H', 'J', 'K', 'L', 'Z', 'X', 'C', 'V', 'B', 'N', 'M', 'q', 'w', 'e', 'r', 't', 'y', 'u', 'i', 'o', 'p', 'a', 's', 'd', 'f', 'g', 'h', 'j', 'k', 'l', 'z', 'x', 'c', 'v', 'b', 'n', 'm', '1', '2', '3', '4', '5', '6', '7', '8', '9', '0', '_'}
	s := make([]byte, 16)
	for i := 0; i < len(s); i++ {
		s[i] = z[rand.Intn(len(z)-1)]
	}

	return string(s)
}

func (c *Client) setCookies(cookies []*http.Cookie) {
	cookieURL, _ := url.Parse(c.buildUrl("/", nil))

	c.http.Jar.SetCookies(cookieURL, cookies)
}

func (c *Client) usingAPIKeyAuth() bool {
	return c.cfg.APIKey != ""
}

func (c *Client) setAPIKeyAuthHeader(req *http.Request) {
	if c.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}
}

func (c *Client) buildUrl(endpoint string, params map[string]string) string {
	apiBase := "/api/v2/"

	// add query params
	queryParams := url.Values{}
	for key, value := range params {
		queryParams.Add(key, value)
	}

	joinedUrl, _ := url.JoinPath(c.cfg.Host, apiBase, endpoint)
	parsedUrl, _ := url.Parse(joinedUrl)
	parsedUrl.RawQuery = queryParams.Encode()

	// make into new string and return
	return parsedUrl.String()
}

func copyBody(src io.ReadCloser) ([]byte, error) {
	b, err := io.ReadAll(src)
	if err != nil {
		// ErrReadingRequestBody
		return nil, err
	}
	src.Close()
	return b, nil
}

func resetBody(request *http.Request, originalBody []byte) {
	request.Body = io.NopCloser(bytes.NewReader(originalBody))
	request.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(originalBody)), nil
	}
}

func drainAndClose(resp *http.Response) {
	if resp != nil && resp.Body != nil {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
}

func isClosedConnectionError(err error) bool {
	if err == nil {
		return false
	}

	// Check for unexpected EOF during request (not response body read)
	// http.Do can return this if connection dies during headers
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}

	// Check for common connection error strings
	errStr := err.Error()
	connectionErrors := []string{
		"use of closed network connection",
		"broken pipe",
		"connection reset by peer",
	}

	for _, connErr := range connectionErrors {
		if strings.Contains(errStr, connErr) {
			return true
		}
	}

	return false
}

// isDialError reports whether err came from the dial, before the request was sent.
func isDialError(err error) bool {
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "dial"
}

// retryDo sends req and retries it. With lostResponseURL set, an attempt that
// fails after the dial is followed by one last attempt to that URL, because
// the server can have built a response that the client did not get. The same
// applies to an attempt that the transport wrote more than one time.
func (c *Client) retryDo(ctx context.Context, req *http.Request, lostResponseURL *url.URL) (*http.Response, error) {
	return c.retryWithClient(ctx, c.http, req, lostResponseURL)
}

func (c *Client) retryWithClient(ctx context.Context, client *http.Client, req *http.Request, lostResponseURL *url.URL) (*http.Response, error) {
	var (
		originalBody []byte
		err          error
		lastChance   bool
		copiesSent   atomic.Int32
	)

	if lostResponseURL != nil {
		req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			WroteRequest: func(info httptrace.WroteRequestInfo) {
				if info.Err == nil {
					copiesSent.Add(1)
				}
			},
		}))
	}

	if req != nil && req.Body != nil {
		originalBody, err = copyBody(req.Body)
	}

	if err != nil {
		return nil, err
	}

	var (
		resp    *http.Response
		lastErr error
	)

	// try request and if fail run 10 retries
	err = retry.Do(func() error {
		if req != nil && req.Body != nil {
			resetBody(req, originalBody)
		}

		copiesSent.Store(0)
		resp, err = client.Do(req)

		if err != nil {
			// Stop when the caller's context ends. An http.Client.Timeout
			// error leaves ctx intact, so that attempt is retried unless
			// it is a POST (see below).
			if ctx.Err() != nil {
				return retry.Unrecoverable(err)
			}

			// Retry a POST only when the dial failed. Any other error may
			// come after the server got the request, and a replay could
			// apply a toggle or a priority change twice. An http.Client.Timeout
			// error hides the dial error, so a POST that times out is never
			// retried. The transport already resends a POST it did not write.
			if req.Method == http.MethodPost && !isDialError(err) {
				return retry.Unrecoverable(err)
			}

			// Drop the other pooled connections, which may be dead too.
			if isClosedConnectionError(err) {
				client.CloseIdleConnections()
			}

			if lostResponseURL != nil && !isDialError(err) {
				if lastChance {
					return retry.Unrecoverable(err)
				}
				lastChance = true
				req = req.Clone(ctx)
				req.URL = lostResponseURL
			}

			return err
		}

		if resp.StatusCode == http.StatusUnauthorized && c.usingAPIKeyAuth() && hasBearerChallenge(resp.Header) {
			drainAndClose(resp)
			return retry.Unrecoverable(&InvalidAPIKeyError{StatusCode: resp.StatusCode})
		}

		// The transport sends a GET again by itself when a reused connection
		// closes before the first byte of the response. A redirect also sends
		// two requests, but to two URLs.
		if lostResponseURL != nil && !lastChance && copiesSent.Load() > 1 && resp.Request.URL.String() == req.URL.String() {
			drainAndClose(resp)
			lastChance = true
			req = req.Clone(ctx)
			req.URL = lostResponseURL
			return errors.New("the transport sent the request again")
		}

		if resp.StatusCode == http.StatusForbidden {
			drainAndClose(resp)
			if c.usingAPIKeyAuth() {
				return nil
			}
			if err := c.LoginCtx(ctx); err != nil {
				return errors.Wrap(err, "qbit re-login failed")
			}
			req = req.Clone(req.Context())
			req.Header.Del("Cookie")
			return errors.New("qbit re-login")
		} else if resp.StatusCode < 500 {
			return nil
		} else if resp.StatusCode >= 500 {
			drainAndClose(resp)
			return retry.Unrecoverable(errors.New("unrecoverable status: %v", resp.StatusCode))
		}

		return nil
	},
		retry.OnRetry(func(n uint, err error) {
			lastErr = err
			c.log.Printf("%q: attempt %d - %v\n", err, n, req.URL.String())
		}),
		retry.Attempts(uint(c.retryAttempts)),
		retry.Context(ctx),
		retry.Delay(c.retryDelay),
		retry.DelayType(func(n uint, err error, config *retry.Config) time.Duration {
			// Retry a reset, broken pipe or unexpected EOF at once, on a pooled
			// or a new connection. Other errors, such as a failed dial, wait
			// the retry delay.
			if isClosedConnectionError(err) {
				return 0
			}
			return retry.FixedDelay(n, err, config)
		}),
		retry.LastErrorOnly(true),
	)

	// retry-go returns only ctx.Err() when ctx ends during the retry delay,
	// so keep the cause of the last attempt.
	if err != nil && err == ctx.Err() && lastErr != nil {
		err = fmt.Errorf("%w (last attempt: %w)", err, lastErr)
	}

	if err != nil {
		return nil, errors.Wrap(err, "error making request")
	}

	return resp, nil
}

// forbiddenAPIKey returns an *InvalidAPIKeyError for a 403 while Config.APIKey
// is set. Use it only on actions that qBittorrent 5.2 and 5.3 answer with 403
// for no other reason than a key they made no session for.
func (c *Client) forbiddenAPIKey(resp *http.Response) error {
	if c.usingAPIKeyAuth() && resp.StatusCode == http.StatusForbidden {
		return &InvalidAPIKeyError{StatusCode: resp.StatusCode}
	}
	return nil
}

// hasBearerChallenge reports whether a WWW-Authenticate value uses the Bearer
// scheme. qBittorrent sends it only for a key that it rejects.
func hasBearerChallenge(h http.Header) bool {
	for _, challenge := range h.Values("WWW-Authenticate") {
		scheme, _, _ := strings.Cut(strings.TrimSpace(challenge), " ")
		if strings.EqualFold(scheme, "Bearer") {
			return true
		}
	}
	return false
}
