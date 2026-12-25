package line

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	gen "github.com/zylen-det/line-tui/pkg"
	"github.com/zylen-det/line-tui/pkg/line/password"
)

const (
	rpcClientTimeout      = 30 * time.Second
	obsMaxRetries         = 5
	albumPreviewChannelID = "1341209850"
	albumPreviewTID       = "f482x482"
)

var (
	obsRetryDelay = 2 * time.Second

	ErrOBSObjectNotFound     = errors.New("LINE OBS object not found")
	ErrOBSEncodingIncomplete = errors.New("LINE OBS object encoding incomplete")
	ErrOBSObjectValidation   = errors.New("LINE OBS object validation failed")
	ErrOBSSizeLimit          = errors.New("OBS object exceeds download size limit")
)

type Client struct {
	HTTPClient        *http.Client
	OBSClient         *http.Client
	PublicMediaClient *http.Client
	AccessToken       string

	// Transport is the endpoint family (LEGY).
	Transport Transport
	// Device overrides the LEGY device profile; LEGYBaseURL overrides the
	// LEGY host (tests only).
	Device      DeviceProfile
	LEGYBaseURL string

	// qrSession and qrNonce carry the LEGY QR nonce to the final login.
	qrSession, qrNonce string

	channelTokenMu    sync.Mutex
	channelTokenCache map[string]cachedChannelAccessToken

	obsTokenMu     sync.Mutex
	obsTokenCache  string
	obsTokenExpiry time.Time

	clockMu     sync.Mutex
	serverClock time.Time
	localClock  time.Time
	// nextAccess records only that a LEGY response carried x-line-next-access;
	// nextAccessChecked, that any LEGY response arrived. The header's value is
	// never read or kept.
	nextAccess, nextAccessChecked bool
}

// ResponseClock returns the Date header of the latest gateway response and
// the local time it arrived, for clock-skew diagnostics. ok is false when no
// response carried a valid Date header.
func (c *Client) ResponseClock() (server, local time.Time, ok bool) {
	c.clockMu.Lock()
	defer c.clockMu.Unlock()
	return c.serverClock, c.localClock, !c.serverClock.IsZero()
}

// NextAccessHeader reports whether any LEGY response to this client carried an
// x-line-next-access header. ok is false until a LEGY response arrives. linejs
// switches to that token; line-cli does not, and records the header's presence
// to learn whether LEGY sends it.
func (c *Client) NextAccessHeader() (seen, ok bool) {
	c.clockMu.Lock()
	defer c.clockMu.Unlock()
	return c.nextAccess, c.nextAccessChecked
}

func (c *Client) recordNextAccess(h http.Header) {
	c.clockMu.Lock()
	defer c.clockMu.Unlock()
	c.nextAccessChecked = true
	if h.Get("x-line-next-access") != "" {
		c.nextAccess = true
	}
}

func (c *Client) recordClock(h http.Header) {
	server, err := http.ParseTime(h.Get("Date"))
	if err != nil {
		return
	}
	c.clockMu.Lock()
	c.serverClock, c.localClock = server, time.Now()
	c.clockMu.Unlock()
}

type OBSDownloadOptions struct {
	// MaxBytes bounds the downloaded object when positive; zero uses 20 MiB plus the authentication tag.
	MaxBytes int64
	TID      string
	OBSPop   string
}

type cachedChannelAccessToken struct {
	token     string
	expiresAt time.Time
}

func NewClient(token string) *Client {
	return &Client{
		HTTPClient:  &http.Client{Timeout: rpcClientTimeout},
		OBSClient:   &http.Client{},
		AccessToken: token,
		Transport:   TransportLEGY,
	}
}

func (c *Client) obsHTTPClient() *http.Client {
	if c.OBSClient != nil {
		return c.OBSClient
	}
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{}
}

func (c *Client) Login(email, pass, certificate string) (*LoginResult, error) {
	// 1. Get RSA Key Info
	rsaKey, err := c.GetRSAKeyInfo()
	if err != nil {
		return nil, fmt.Errorf("failed to get RSA key info: %w", err)
	}

	// 2. Encrypt Password
	encryptedPass, err := password.EncryptPassword(email, pass, rsaKey.SessionKey, rsaKey.NValue, rsaKey.EValue)
	if err != nil {
		return nil, fmt.Errorf("failed to encrypt password: %w", err)
	}

	// 3. Generate E2EE Secret
	secretRes, err := c.loginSecret()
	if err != nil {
		return nil, fmt.Errorf("failed to generate e2ee secret: %w", err)
	}

	// 4. LoginV2
	// Identifier is KeyName when using RSA; certificate allows skipping PIN verification
	noE2EE := false
	respBytes, err := c.LoginV2(rsaKey.KeyName, encryptedPass, certificate, secretRes.Secret)
	if err != nil && isLoginNotSupported(err) {
		// LSOFF: E2EE login not supported, retry without secret using fresh RSA key
		log.Printf("[LINE] E2EE login not supported, retrying without secret (LSOFF)")
		noE2EE = true
		rsaKey2, err2 := c.GetRSAKeyInfo()
		if err2 != nil {
			return nil, fmt.Errorf("failed to get RSA key info for LSOFF retry: %w", err2)
		}
		encryptedPass2, err2 := password.EncryptPassword(email, pass, rsaKey2.SessionKey, rsaKey2.NValue, rsaKey2.EValue)
		if err2 != nil {
			return nil, fmt.Errorf("failed to encrypt password for LSOFF retry: %w", err2)
		}
		// LINEJS sends the saved certificate on this type-0 login too.
		respBytes, err = c.LoginV2WithType(0, rsaKey2.KeyName, encryptedPass2, certificate, "")
	}
	if err != nil {
		return nil, fmt.Errorf("login failed: %w", err)
	}

	var wrapper struct {
		Code    int         `json:"code"`
		Message string      `json:"message"`
		Data    LoginResult `json:"data"`
	}
	if err := json.Unmarshal(respBytes, &wrapper); err != nil {
		return nil, fmt.Errorf("failed to parse login response: %w", err)
	}
	if wrapper.Code != 0 {
		return nil, fmt.Errorf("loginV2 failed: %s (code %d)", wrapper.Message, wrapper.Code)
	}
	res := wrapper.Data
	if res.PinCode != "" {
		res.Pin = res.PinCode
	} else {
		res.Pin = secretRes.Pin // Store locally for display
	}

	res.NoE2EE = noE2EE

	// Prefer the V3 token if present, otherwise fall back to legacy authToken.
	// LINE returns only the V3 token when re-authenticating with a stored
	// certificate, so callers that key on AuthToken would otherwise fall into
	// the PIN flow despite the login succeeding.
	if res.TokenV3IssueResult != nil && res.TokenV3IssueResult.AccessToken != "" {
		res.AuthToken = res.TokenV3IssueResult.AccessToken
		c.AccessToken = res.TokenV3IssueResult.AccessToken
	} else if res.AuthToken != "" {
		c.AccessToken = res.AuthToken
	}
	return &res, nil
}

// ClearLoginKey releases the email flow's ephemeral key after completion or
// failure. Call only after keychain export. An active QR lease cannot be cleared.
func (c *Client) ClearLoginKey() error {
	return gen.GetGoRunner().ClearLoginKey()
}

func isLoginNotSupported(err error) bool {
	if err == nil {
		return false
	}
	if isExceptionCode(err, "TalkException", 89) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "\"code\":89") || strings.Contains(msg, "not supported")
}

func (c *Client) WaitForLogin(verifier string, noE2EE bool) (*LoginResult, error) {
	return c.legyWaitForLogin(verifier, noE2EE)
}

func (c *Client) loginPollHTTPClient(timeout time.Duration) *http.Client {
	pollClient := &http.Client{Timeout: timeout}
	if c.HTTPClient != nil && c.HTTPClient.Transport != nil {
		pollClient.Transport = c.HTTPClient.Transport
	}
	return pollClient
}

func (c *Client) GetRSAKeyInfo() (*RSAKeyInfo, error) {
	// callRPC args marshals to [1]
	resp, err := c.callRPC("TalkService", "getRSAKeyInfo", 1)
	if err != nil {
		return nil, err
	}
	var wrapper struct {
		Code    int        `json:"code"`
		Message string     `json:"message"`
		Data    RSAKeyInfo `json:"data"`
	}
	if err := json.Unmarshal(resp, &wrapper); err != nil {
		return nil, err
	}
	return &wrapper.Data, nil
}

func (c *Client) callRPC(service, method string, args ...interface{}) ([]byte, error) {
	return c.callRPCContext(context.Background(), service, method, args...)
}

func (c *Client) callRPCContext(ctx context.Context, service, method string, args ...interface{}) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.callLEGYRPC(ctx, service, method, args)
}

func (c *Client) callShopRPC(service, method string, args ...interface{}) ([]byte, error) {
	return nil, fmt.Errorf("%s/%s is not available over LEGY", service, method)
}

func (c *Client) RefreshAccessToken(refreshToken string) (*TokenV3IssueResult, error) {
	return c.RefreshAccessTokenContext(context.Background(), refreshToken, 0)
}

func (c *Client) RefreshAccessTokenContext(ctx context.Context, refreshToken string, _ int) (*TokenV3IssueResult, error) {
	return c.legyRefreshAccessToken(ctx, refreshToken)
}

func parseTokenRefresh(body []byte) (*TokenV3IssueResult, error) {
	var envelope struct {
		TokenV3IssueResult
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, requestFailure("response_envelope", fmt.Errorf("failed to parse refresh response: %w", err))
	}
	res := envelope.TokenV3IssueResult
	if data := bytes.TrimSpace(envelope.Data); len(data) > 0 && !bytes.Equal(data, []byte("null")) {
		res = TokenV3IssueResult{}
		if err := json.Unmarshal(data, &res); err != nil {
			return nil, requestFailure("response_envelope", fmt.Errorf("failed to parse refresh response: %w", err))
		}
	}
	// A success reply without an access token must not clear credentials; the
	// caller keeps the saved session and reports the failure.
	if res.AccessToken == "" {
		return nil, requestFailure("response_envelope", errors.New("refresh response missing access token"))
	}
	return &res, nil
}

const OBSBaseURL = "https://obs.line-apps.com"

// obsTypeFromSID maps the OBS SID to the correct "type" field in X-Obs-Params.
// Encrypted endpoints (emi/emv/emf/ema) expect "file" since the data is opaque binary.
// The plain "m" endpoint defaults to "image" — use UploadOBSPlain for other types.
func obsTypeFromSID(sid string) string {
	if sid == "m" {
		return "image"
	}
	return "file"
}

// UploadOBSPlain uploads plain (non-E2EE) media to a specific OID via the "m" endpoint.
// obsType should be "image", "video", "audio", or "file".
func (c *Client) UploadOBSPlain(data []byte, oid string, obsType string) error {
	return c.UploadOBSPlainContext(context.Background(), data, oid, obsType)
}

func (c *Client) UploadOBSPlainContext(ctx context.Context, data []byte, oid string, obsType string) error {
	obsToken, err := c.AcquireEncryptedAccessTokenContext(ctx)
	if err != nil {
		return fmt.Errorf("failed to acquire OBS token: %w", err)
	}

	url := fmt.Sprintf("%s/r/talk/m/%s", OBSBaseURL, oid)

	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("failed to create OBS request: %w", err)
	}

	name := fmt.Sprintf("%d", time.Now().UnixMilli())
	if obsType == "image" {
		name += ".jpg"
	}
	obsParams := map[string]string{
		"ver":  "2.0",
		"name": name,
		"type": obsType,
	}
	obsParamsJSON, _ := json.Marshal(obsParams)
	obsParamsB64 := base64.StdEncoding.EncodeToString(obsParamsJSON)

	c.setClientIdentity(req)
	req.Header.Set("x-lal", "en_US")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Obs-Params", obsParamsB64)
	req.Header.Set("x-line-access", obsToken)

	if err := ctx.Err(); err != nil {
		return err
	}
	resp, err := doLINERequest(c.obsHTTPClient(), req)
	if err != nil {
		return fmt.Errorf("OBS upload request failed: %w", err)
	}

	_, err = readResponseBody(resp, maxOBSMetadataBytes)
	if err != nil {
		return err
	}

	if resp.StatusCode != 200 && resp.StatusCode != 201 {
		return fmt.Errorf("OBS upload failed (%d)", resp.StatusCode)
	}

	return nil
}

// UploadOBS uploads media to LINE's Object Storage and returns the Object ID (OID).
// Default uses "emi" SID for images
func (c *Client) UploadOBS(data []byte) (string, error) {
	return c.UploadOBSWithSID(data, "emi")
}

// SID: emi (images), emv (videos), ema (audio), emf (files)
func (c *Client) UploadOBSWithSID(data []byte, sid string) (string, error) {
	return c.UploadOBSWithSIDContext(context.Background(), data, sid)
}

func (c *Client) UploadOBSWithSIDContext(ctx context.Context, data []byte, sid string) (string, error) {
	// First, acquire the OBS-specific encrypted access token
	obsToken, err := c.AcquireEncryptedAccessTokenContext(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to acquire OBS token: %w", err)
	}

	// Generate a random Request ID (UUID-like)
	reqIDBytes := make([]byte, 16)
	if _, err := rand.Read(reqIDBytes); err != nil {
		return "", fmt.Errorf("failed to generate reqID: %w", err)
	}
	reqID := fmt.Sprintf("%x-%x-%x-%x-%x", reqIDBytes[0:4], reqIDBytes[4:6], reqIDBytes[6:8], reqIDBytes[8:10], reqIDBytes[10:])

	url := fmt.Sprintf("%s/r/talk/%s/reqid-%s", OBSBaseURL, sid, reqID)

	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(data))
	if err != nil {
		return "", fmt.Errorf("failed to create OBS request: %w", err)
	}

	// Construct X-Obs-Params header (base64 encoded JSON)
	obsParams := map[string]string{
		"ver":  "2.0",
		"name": fmt.Sprintf("%d", time.Now().UnixMilli()),
		"type": obsTypeFromSID(sid),
	}
	obsParamsJSON, _ := json.Marshal(obsParams)
	obsParamsB64 := base64.StdEncoding.EncodeToString(obsParamsJSON)

	c.setClientIdentity(req)
	req.Header.Set("x-lal", "en_US")
	// OBS expects application/octet-stream for binary uploads
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Obs-Params", obsParamsB64)

	// Use the OBS-specific access token
	req.Header.Set("x-line-access", obsToken)

	if err := ctx.Err(); err != nil {
		return "", err
	}
	resp, err := doLINERequest(c.obsHTTPClient(), req)
	if err != nil {
		return "", fmt.Errorf("OBS upload request failed: %w", err)
	}

	_, err = readResponseBody(resp, maxOBSMetadataBytes)
	if err != nil {
		return "", err
	}

	if resp.StatusCode != 200 && resp.StatusCode != 201 {
		return "", fmt.Errorf("OBS upload failed (%d)", resp.StatusCode)
	}

	// The OID is typically returned in the x-obs-oid header
	oid := resp.Header.Get("x-obs-oid")
	if oid == "" {
		// Fallback: checks if reqID is used as OID or if body contains it (rare for this endpoint)
		return "", fmt.Errorf("OBS upload succeeded but no x-obs-oid header returned")
	}

	return oid, nil
}

// UploadOBSWithOID uploads data to a specific OID (used for preview/thumbnail uploads)
func (c *Client) UploadOBSWithOID(data []byte, oid string) error {
	return c.UploadOBSWithOIDAndSID(data, oid, "emi")
}

// UploadOBSWithOIDAndSID uploads data to a specific OID with a specific SID
func (c *Client) UploadOBSWithOIDAndSID(data []byte, oid string, sid string) error {
	return c.UploadOBSWithOIDAndSIDContext(context.Background(), data, oid, sid)
}

// UploadOBSWithOIDAndSIDContext uploads a prepared encrypted preview once.
func (c *Client) UploadOBSWithOIDAndSIDContext(ctx context.Context, data []byte, oid string, sid string) error {
	obsToken, err := c.AcquireEncryptedAccessTokenContext(ctx)
	if err != nil {
		return fmt.Errorf("failed to acquire OBS token: %w", err)
	}

	url := fmt.Sprintf("%s/r/talk/%s/%s", OBSBaseURL, sid, oid)

	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("failed to create OBS request: %w", err)
	}

	// Construct X-Obs-Params header (base64 encoded JSON)
	obsParams := map[string]string{
		"ver":  "2.0",
		"name": fmt.Sprintf("%d", time.Now().UnixMilli()),
		"type": obsTypeFromSID(sid),
	}
	obsParamsJSON, _ := json.Marshal(obsParams)
	obsParamsB64 := base64.StdEncoding.EncodeToString(obsParamsJSON)

	c.setClientIdentity(req)
	req.Header.Set("x-lal", "en_US")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Obs-Params", obsParamsB64)
	req.Header.Set("x-line-access", obsToken)

	if err := ctx.Err(); err != nil {
		return err
	}
	resp, err := doLINERequest(c.obsHTTPClient(), req)
	if err != nil {
		return fmt.Errorf("OBS upload request failed: %w", err)
	}

	_, err = readResponseBody(resp, maxOBSMetadataBytes)
	if err != nil {
		return err
	}

	if resp.StatusCode != 200 && resp.StatusCode != 201 {
		return fmt.Errorf("OBS upload failed (%d)", resp.StatusCode)
	}

	return nil
}

// DownloadOBS retrieves media from LINE's Object Storage using the OID.
func (c *Client) DownloadOBS(ctx context.Context, oid string, messageID string) ([]byte, error) {
	return c.DownloadOBSWithSID(ctx, oid, messageID, "emi")
}

func (c *Client) DownloadOBSWithOptions(ctx context.Context, oid string, messageID string, opts OBSDownloadOptions) ([]byte, error) {
	return c.DownloadOBSWithSIDOptions(ctx, oid, messageID, "emi", opts)
}

func (c *Client) DownloadOBSWithSID(ctx context.Context, oid string, messageID string, sid string) ([]byte, error) {
	return c.DownloadOBSWithSIDOptions(ctx, oid, messageID, sid, OBSDownloadOptions{})
}

func (c *Client) DownloadOBSWithSIDOptions(ctx context.Context, oid string, messageID string, sid string, opts OBSDownloadOptions) ([]byte, error) {
	return c.downloadOBSWithServiceAndSIDOptions(ctx, "talk", sid, oid, messageID, opts)
}

// DownloadOBSPublicResource downloads a public OBS resource referenced by
// message content metadata. Relative paths starting with "/" are fetched from
// OBSBaseURL; absolute http(s) URLs are fetched via the SSRF-hardened public
// media client without LINE authentication headers.
func (c *Client) DownloadOBSPublicResource(ctx context.Context, resourceURL string) ([]byte, error) {
	return c.DownloadOBSPublicResourceWithOptions(ctx, resourceURL, OBSDownloadOptions{})
}

// DownloadOBSPublicResourceWithOptions downloads a public OBS resource path or
// external http(s) DOWNLOAD_URL while enforcing opts.MaxBytes and network
// safety policies. LINE auth headers are never sent.
func (c *Client) DownloadOBSPublicResourceWithOptions(ctx context.Context, resourceURL string, opts OBSDownloadOptions) ([]byte, error) {
	parsed, err := url.Parse(resourceURL)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid resource URL", ErrPublicMediaBlocked)
	}
	var (
		resp *http.Response
	)
	if parsed.IsAbs() {
		if _, _, err := validatePublicMediaURL(parsed); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, resourceURL, nil)
		if err != nil {
			return nil, fmt.Errorf("failed to create public media request: %w", err)
		}
		req.Header.Set("User-Agent", c.userAgent())
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		resp, err = c.publicMediaHTTPClient().Do(req)
		if err != nil {
			return nil, err
		}
	} else {
		if parsed.Host != "" || !strings.HasPrefix(parsed.Path, "/") || strings.HasPrefix(resourceURL, "//") {
			return nil, fmt.Errorf("%w: public resource must be an absolute path or http(s) URL", ErrPublicMediaBlocked)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, OBSBaseURL+resourceURL, nil)
		if err != nil {
			return nil, fmt.Errorf("failed to create public OBS resource request: %w", err)
		}
		req.Header.Set("User-Agent", c.userAgent())
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		resp, err = doLINERequest(c.obsHTTPClient(), req)
		if err != nil {
			return nil, fmt.Errorf("public OBS resource request failed: %w", err)
		}
	}
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = maxMediaResponseBytes
	}
	switch resp.StatusCode {
	case http.StatusOK:
		body, readErr := readResponseBody(resp, maxBytes)
		if errors.Is(readErr, ErrResponseTooLarge) {
			return nil, ErrOBSSizeLimit
		}
		if readErr != nil {
			return nil, fmt.Errorf("failed to read public resource response: %w", readErr)
		}
		return body, nil
	case http.StatusAccepted:
		_, _ = readResponseBody(resp, maxErrorResponseBytes)
		return nil, ErrOBSEncodingIncomplete
	case http.StatusNotFound:
		_, _ = readResponseBody(resp, maxErrorResponseBytes)
		return nil, ErrOBSObjectNotFound
	default:
		_, _ = readResponseBody(resp, maxErrorResponseBytes)
		return nil, &PublicMediaStatusError{Status: resp.StatusCode}
	}
}

// DownloadOBSResource retrieves a non-talk resource using the service, SID,
// and OID supplied by LINE metadata. Album post previews use service "album"
// and SID "a".
func (c *Client) DownloadOBSResource(ctx context.Context, service, sid, oid, messageID string) ([]byte, error) {
	return c.downloadOBSWithServiceAndSIDOptions(ctx, service, sid, oid, messageID, OBSDownloadOptions{})
}

// DownloadAlbumPreview retrieves the thumbnail referenced by an album post
// notification. Album thumbnails use a dedicated TID and are authorized by the
// notification's chatId through LINE's Chrome home channel token.
func (c *Client) DownloadAlbumPreview(ctx context.Context, oid, chatID, albumID string) ([]byte, error) {
	if err := validateAlbumPreviewInputs(oid, chatID, albumID); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	channelToken, err := c.AcquireChannelAccessTokenContext(ctx, albumPreviewChannelID)
	if err != nil {
		return nil, fmt.Errorf("failed to acquire album preview channel token: %w", err)
	}

	requestURL := fmt.Sprintf(
		"%s/r/album/a/%s/%s",
		OBSBaseURL,
		url.PathEscape(oid),
		albumPreviewTID,
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create album preview request: %w", err)
	}
	req.Header.Set("User-Agent", c.userAgent())
	req.Header.Set("X-Line-ChannelToken", channelToken)
	req.Header.Set("X-Line-Mid", chatID)
	if albumID != "" {
		req.Header.Set("X-Line-Album", albumID)
	}
	if c.AccessToken != "" {
		req.Header.Set("X-Line-Access", c.AccessToken)
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resp, err := doLINERequest(c.obsHTTPClient(), req)
	if err != nil {
		return nil, fmt.Errorf("OBS download request failed: %w", err)
	}
	body, readErr := readResponseBody(resp, maxAlbumPreviewBytes)
	switch resp.StatusCode {
	case http.StatusOK:
		if errors.Is(readErr, ErrResponseTooLarge) {
			return nil, ErrOBSSizeLimit
		}
		if readErr != nil {
			return nil, fmt.Errorf("failed to read OBS response body: %w", readErr)
		}
		return body, nil
	case http.StatusAccepted:
		return nil, ErrOBSEncodingIncomplete
	case http.StatusNotFound:
		return nil, ErrOBSObjectNotFound
	default:
		// Preserve status classification (including 401/403 recovery) without
		// exposing raw OBS error bodies or misclassifying >4 KiB error pages.
		return nil, &ResponseError{Status: resp.StatusCode}
	}
}

func validateAlbumPreviewInputs(oid, chatID, albumID string) error {
	if oid == "" || len(oid) > 256 || !utf8.ValidString(oid) ||
		oid == "." || strings.Contains(oid, "..") || strings.ContainsAny(oid, "/\\") ||
		strings.ContainsFunc(oid, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return errors.New("invalid album preview OID")
	}
	if chatID == "" || len(chatID) > 256 || !isHeaderSafeToken(chatID) {
		return errors.New("invalid album preview chat ID")
	}
	if albumID != "" && (len(albumID) > 256 || !isHeaderSafeToken(albumID)) {
		return errors.New("invalid album preview album ID")
	}
	return nil
}

func isHeaderSafeToken(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 0x21 || r > 0x7E {
			return false
		}
	}
	return true
}

func (c *Client) downloadOBSWithServiceAndSIDOptions(ctx context.Context, service, sid, oid, messageID string, opts OBSDownloadOptions) ([]byte, error) {
	if service == "" || sid == "" || oid == "" {
		return nil, errors.New("OBS service, SID, and OID are required")
	}

	// URL structure: https://obs.line-apps.com/r/{service}/{SID}/{OID}
	obsURL := fmt.Sprintf(
		"%s/r/%s/%s/%s",
		OBSBaseURL,
		url.PathEscape(service),
		url.PathEscape(sid),
		url.PathEscape(oid),
	)
	objectInfoURL := obsURL
	if opts.TID != "" {
		obsURL += "/" + url.PathEscape(opts.TID)
	}
	if opts.OBSPop != "" {
		query := "?p=" + url.QueryEscape(opts.OBSPop)
		objectInfoURL += query
		obsURL += query
	}

	obsToken, err := c.AcquireEncryptedAccessTokenContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to acquire encrypted access token: %w", err)
	}

	// Chrome preflights object_info.obs before downloading media. This is
	// important because a missing object and an object that is still encoding
	// require different client behavior.
	for attempt := 0; attempt <= obsMaxRetries; attempt++ {
		err = c.checkOBSObjectReady(ctx, objectInfoURL, obsToken, messageID)
		if err == nil {
			var data []byte
			data, err = c.downloadOBSObject(ctx, obsURL, obsToken, messageID, opts.MaxBytes)
			if err != nil && (opts.TID == "original" || opts.TID == "preview") && isOBSHTTPStatus(err, http.StatusNotFound) {
				data, err = c.downloadOBSObject(ctx, objectInfoURL, obsToken, messageID, opts.MaxBytes)
			}
			if err == nil {
				return data, nil
			}
		}
		if !errors.Is(err, ErrOBSEncodingIncomplete) {
			return nil, err
		}
		if attempt >= obsMaxRetries {
			return nil, fmt.Errorf("%w after %d retries", ErrOBSEncodingIncomplete, obsMaxRetries)
		}
		if err = waitForOBSRetry(ctx); err != nil {
			return nil, err
		}
	}

	return nil, fmt.Errorf("%w after %d retries", ErrOBSEncodingIncomplete, obsMaxRetries)
}

type obsObjectInfo struct {
	Status       string `json:"status"`
	EncodeStatus string `json:"encodeStatus"`
}

func (c *Client) checkOBSObjectReady(ctx context.Context, obsURL, obsToken, messageID string) error {
	parsedURL, err := url.Parse(obsURL)
	if err != nil {
		return fmt.Errorf("failed to parse OBS object URL: %w", err)
	}
	parsedURL.Path = strings.TrimSuffix(parsedURL.Path, "/") + "/object_info.obs"

	req, err := c.newOBSDownloadRequest(ctx, parsedURL.String(), obsToken, messageID)
	if err != nil {
		return fmt.Errorf("failed to create OBS object info request: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	resp, err := doLINERequest(c.obsHTTPClient(), req)
	if err != nil {
		return fmt.Errorf("OBS object info request failed: %w", err)
	}
	body, readErr := readResponseBody(resp, maxOBSMetadataBytes)
	if readErr != nil {
		return fmt.Errorf("failed to read OBS object info response: %w", readErr)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("OBS object info failed (%d): %s", resp.StatusCode, string(body))
	}

	var info obsObjectInfo
	if err = json.Unmarshal(body, &info); err != nil {
		return fmt.Errorf("%w: invalid response: %v", ErrOBSObjectValidation, err)
	}
	switch info.Status {
	case "notexist":
		return ErrOBSObjectNotFound
	case "exist":
		if info.EncodeStatus == "ing" {
			return ErrOBSEncodingIncomplete
		}
		return nil
	default:
		return fmt.Errorf("%w: unexpected status %q", ErrOBSObjectValidation, info.Status)
	}
}

type obsHTTPStatusError struct {
	status int
	body   string
}

func (e *obsHTTPStatusError) Error() string {
	return fmt.Sprintf("OBS download failed (%d): %s", e.status, e.body)
}

func isOBSHTTPStatus(err error, status int) bool {
	var statusErr *obsHTTPStatusError
	return errors.As(err, &statusErr) && statusErr.status == status
}

func (c *Client) downloadOBSObject(ctx context.Context, obsURL, obsToken, messageID string, maxBytes int64) ([]byte, error) {
	req, err := c.newOBSDownloadRequest(ctx, obsURL, obsToken, messageID)
	if err != nil {
		return nil, fmt.Errorf("failed to create OBS download request: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resp, err := doLINERequest(c.obsHTTPClient(), req)
	if err != nil {
		return nil, fmt.Errorf("OBS download request failed: %w", err)
	}
	switch resp.StatusCode {
	case http.StatusOK:
		if maxBytes == 0 {
			maxBytes = maxMediaResponseBytes
		}
		body, readErr := readResponseBody(resp, maxBytes)
		if errors.Is(readErr, ErrResponseTooLarge) {
			return nil, ErrOBSSizeLimit
		}
		if readErr != nil {
			return nil, fmt.Errorf("failed to read OBS response body: %w", readErr)
		}
		return body, nil
	case http.StatusAccepted:
		_, _ = readResponseBody(resp, maxOBSMetadataBytes)
		return nil, ErrOBSEncodingIncomplete
	default:
		body, _ := readResponseBody(resp, maxOBSMetadataBytes)
		return nil, &obsHTTPStatusError{status: resp.StatusCode, body: string(body)}
	}
}

func (c *Client) newOBSDownloadRequest(ctx context.Context, requestURL, obsToken, messageID string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return nil, err
	}
	c.setClientIdentity(req)
	if obsToken != "" {
		req.Header.Set("x-line-access", obsToken)
	}
	if messageID != "" {
		req.Header.Set("x-talk-meta", c.constructTalkMeta(messageID))
	}
	return req, nil
}

func waitForOBSRetry(ctx context.Context) error {
	if obsRetryDelay <= 0 {
		return nil
	}
	timer := time.NewTimer(obsRetryDelay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// this builds x-talk-meta
// base64(json({"message": base64(thrift_message)}))
func (c *Client) constructTalkMeta(messageID string) string {
	// [field_type][field_id_16bit][string_length_32bit][string_bytes]...[stop_byte]
	var buf bytes.Buffer

	// Field 4 (id) - STRING type (0x0B)
	buf.WriteByte(0x0B)                                          // TType.STRING
	binary.Write(&buf, binary.BigEndian, uint16(4))              // field ID = 4
	binary.Write(&buf, binary.BigEndian, uint32(len(messageID))) // string length
	buf.WriteString(messageID)                                   // message ID

	// required to send a valid struct
	buf.WriteByte(0x0F)                              // TType.LIST
	binary.Write(&buf, binary.BigEndian, uint16(27)) // field ID = 27
	buf.WriteByte(0x0C)                              // element type = STRUCT
	binary.Write(&buf, binary.BigEndian, uint32(0))  // list size = 0

	buf.WriteByte(0x00)

	thriftB64 := base64.StdEncoding.EncodeToString(buf.Bytes())

	metaJSON := map[string]string{"message": thriftB64}
	metaBytes, _ := json.Marshal(metaJSON)

	return base64.StdEncoding.EncodeToString(metaBytes)
}

func (c *Client) GetPageInfo(url string) (*PageInfoResult, error) {
	return nil, errors.New("GetPageInfo is not available over LEGY")
}
