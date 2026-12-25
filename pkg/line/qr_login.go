package line

// QR login protocol client (PLAN.md phase 1).
//
// Static protocol evidence: official LINE Chrome Extension 3.7.2, inspected
// read-only from the LY Corporation Chrome Web Store package. Manifest
// version 3.7.2; static/js/main.js SHA-256
// 2912a06d868c2829636be1613c622f28807efe74a7868cfb143678a38b80cc2a;
// static/js/ltsmSandbox.js SHA-256
// 5c66cba945cc039d817e87fef2aa1e28c8adb7be0f94fca5b95bb6bcf5a07c94.
// These are static source observations, not live protocol validation.
//
// Concrete source anchors in main.js (minified identifiers):
//   - SD(e,t) builds POST calls: (config, ...args) => POST `/api/${e}` with
//     the argument array as the JSON body. QR endpoints:
//     talk/thrift/LoginQrCode/SecondaryQrCodeLoginService/{createSession,
//     createQrCode, verifyCertificate, createPinCode, qrCodeLoginV2} and
//     talk/thrift/LoginQrCode/SecondaryQrCodeLoginPermitNoticeService/
//     {checkQrCodeVerified, checkPinCodeVerified}.
//   - QrCodeLoginV2 request: {systemName:"CHROMEOS", modelName:"CHROME",
//     autoLoginIsRequired:false, authSessionId} wrapped in a one-element
//     array; response destructured as {certificate, metaData,
//     tokenV3IssueResult}.
//   - Scan poll: checkQrCodeVerified with {authSessionId}, headers
//     {"X-Line-Session-ID": session, "X-LST": longPollingIntervalSec*Dd}
//     where Dd=1e3, and retryCount=longPollingMaxCount-1 with
//     retryCondition Ez.
//   - Ez(e) is exactly 410 === pM(e)?.statusCode, where pM returns
//     e.response.data.data only when the gateway body code is
//     RESPONSE_HTTP_ERROR=10052. Never conflate this nested status with an
//     outer HTTP 410 or a service error code.
//   - Gateway retry interceptor: initial delay UD=Dd (1s), next delay
//     Math.min(2*delay, 3e4) (doubling, capped at 30s).
//   - PIN poll: checkPinCodeVerified with {authSessionId}, headers
//     {"X-Line-Session-ID": session, "X-LST": rH} where rH=11e4 (110000ms);
//     createPinCode returns {pinCode}.
//   - verifyCertificate posts {authSessionId, certificate}; Chrome catches
//     every rejection and falls back to PIN. A user-reported first-login
//     diagnostic on 2026-09-27 evidenced HTTP 400, gateway 10051, service 2.
//     Only that tuple with an empty certificate permits PIN fallback here;
//     other errors and saved-certificate rejection remain unclassified.
//   - QR metadata is inspected for errorCode absent/SUCCESS plus keyId
//     before unwrapping keys. Absence of keyId is not evidence of an
//     explicit LSOFF capability, and no LSOFF metadata shape is evidenced.
//
// Unknowns requiring live validation (do not invent): the outer HTTP status
// and wire envelope for scan polling, other invalid/missing-certificate
// error codes, LSON/LSOFF metaData shapes, and the displacement boundary of
// qrCodeLoginV2.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	gatewayResponseHTTPError = 10052
	qrPinLongPollWait        = 110 * time.Second
	qrRetryInitialDelay      = time.Second
	qrRetryMaxDelay          = 30 * time.Second

	// CLI policy bounds, not server protocol constants.
	qrLongPollMargin     = 30 * time.Second
	qrMaxBodyBytes       = 1 << 20
	qrMaxPollIntervalSec = 3600
	qrMaxPollCount       = 1000
)

var (
	// ErrQRCodeExpired means all scan polls for one QR session returned the
	// evidenced wrapped 410. Only this error permits a fresh QR attempt.
	ErrQRCodeExpired = errors.New("QR code expired before scan")
	// ErrQRCertificateRejected identifies the evidenced empty-certificate response.
	// Unknown failures, including unverified saved-certificate rejection, propagate.
	ErrQRCertificateRejected = errors.New("QR certificate rejected")
	ErrQRPinTimeout          = errors.New("PIN approval timed out")
)

// QRError carries structured LINE QR login exception metadata parsed from a
// gateway error envelope. Its Error() output formats only numeric codes and
// recognized safe enum tokens, never arbitrary server bodies or secrets.
type QRError struct {
	Method       string
	HTTPStatus   int
	GatewayCode  int
	Code         *int
	Reason       string
	AlertMessage string
}

func (e *QRError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "QR %s failed (HTTP %d, gateway code %d", e.Method, e.HTTPStatus, e.GatewayCode)
	if e.Code != nil {
		fmt.Fprintf(&b, ", code %d", *e.Code)
	}
	if reason := e.SafeReason(); reason != "" {
		fmt.Fprintf(&b, ", reason %s", reason)
	}
	b.WriteByte(')')
	return b.String()
}

// SafeReason returns e.Reason only when it is a safe, bounded uppercase enum
// token, never arbitrary server text.
func (e *QRError) SafeReason() string {
	if e == nil {
		return ""
	}
	reason := strings.TrimSpace(e.Reason)
	if !isSafeEnumToken(reason) {
		return ""
	}
	return reason
}

// QRServiceError retains numeric classification without retaining server
// messages, exception names, URLs, or raw response bodies. No certificate
// rejection code is classified outside the narrowly evidenced verification case.
type QRServiceError struct {
	Method      string
	HTTPStatus  int
	Code        int
	StatusCode  int
	ServiceCode *int
	Detail      *QRError
}

func (e *QRServiceError) Error() string {
	return fmt.Sprintf("QR %s failed (HTTP %d, gateway code %d)", e.Method, e.HTTPStatus, e.Code)
}

func (e *QRServiceError) Unwrap() error {
	if e.Detail == nil {
		return nil
	}
	return e.Detail
}

// QRCompleteError marks possible dispatch, including a lost response. A true
// Dispatched value is conservative: it does not assert remote approval.
// Callers must never replay final login automatically.
type QRCompleteError struct {
	Dispatched bool
	// Approved means a successful response contained an access token, but
	// required encryption metadata could not be used. No local session was saved.
	Approved bool
	err      error
}

func (e *QRCompleteError) Error() string {
	if e.Approved {
		return fmt.Sprintf("QR login approved but encryption setup is incomplete: %v", e.err)
	}
	if e.Dispatched {
		return fmt.Sprintf("QR final login may have completed remotely: %v", e.err)
	}
	return fmt.Sprintf("QR final login was not dispatched: %v", e.err)
}

func (e *QRCompleteError) Unwrap() error { return e.err }

// QRMetadataError reports unusable final-login metadata after LINE issued a
// token. It never implies that Letter Sealing is disabled. Fields hold only
// fixed words and a count, never server names or values: MetaData and the key
// fields are absent, null, empty, or present, where present does not mean valid.
// ErrorCode is absent, SUCCESS, or other.
type QRMetadataError struct {
	MetaData          string
	ErrorCode         string
	KeyID             string
	PublicKey         string
	EncryptedKeyChain string
	E2EEVersion       string
	// OtherFields counts unrecognized metaData fields, which can reveal renamed
	// keys that would otherwise look absent.
	OtherFields int
}

func (e *QRMetadataError) Error() string {
	return fmt.Sprintf("QR final login returned unusable Letter Sealing metadata (%s)", e.Diagnostic())
}

// Diagnostic is safe to display because it contains no server-supplied text.
func (e *QRMetadataError) Diagnostic() string {
	return fmt.Sprintf("metaData %s, errorCode %s, keyId %s, publicKey %s, encryptedKeyChain %s, e2eeVersion %s, other fields %d",
		e.MetaData, e.ErrorCode, e.KeyID, e.PublicKey, e.EncryptedKeyChain, e.E2EEVersion, e.OtherFields)
}

// QRChallenge contains sensitive, ephemeral login data. Orchestration appends
// the public key, owns its lifetime, and must not log or persist this value.
type QRChallenge struct {
	AuthSessionID       string
	CallbackURL         string
	LongPollIntervalSec int
	LongPollMaxCount    int
}

type qrSessionRequest struct {
	AuthSessionID string `json:"authSessionId"`
}

// BeginQRLogin creates one fresh server session and retrieves its challenge.
// It does not create the login curve key or regenerate expired challenges.
func (c *Client) BeginQRLogin(ctx context.Context) (*QRChallenge, error) {
	return c.legyBeginQRLogin(ctx)
}

// WaitForQRScan repeats only recognized wrapped-410 scan polls, on the same
// session, with bounded backoff. Other failures never signal expiry.
func (c *Client) WaitForQRScan(ctx context.Context, challenge *QRChallenge) error {
	return c.waitForQRScan(ctx, challenge, qrSleep)
}

// A per-call sleeper keeps retry tests deterministic without global overrides.
func (c *Client) waitForQRScan(ctx context.Context, challenge *QRChallenge, sleep func(context.Context, time.Duration) error) error {
	if challenge == nil || challenge.AuthSessionID == "" {
		return errors.New("QR scan requires a session ID")
	}
	if err := validateQRPollParams(challenge.LongPollIntervalSec, challenge.LongPollMaxCount); err != nil {
		return err
	}
	return c.legyWaitForQRScan(ctx, challenge, sleep)
}

// VerifyQRCertificate submits even an empty certificate on a first login.
func (c *Client) VerifyQRCertificate(ctx context.Context, sessionID, certificate string) error {
	if sessionID == "" {
		return errors.New("QR certificate verification requires a session ID")
	}
	err := c.legyVerifyQRCertificate(ctx, sessionID, certificate)
	var response *QRServiceError
	if certificate == "" && errors.As(err, &response) && response.Method == "verifyCertificate" &&
		response.HTTPStatus == http.StatusBadRequest && response.Code == 10051 &&
		response.ServiceCode != nil && *response.ServiceCode == 2 {
		return errors.Join(ErrQRCertificateRejected, err)
	}
	return err
}

// CreateQRPin returns the server's PIN verbatim, including any leading zeros.
func (c *Client) CreateQRPin(ctx context.Context, sessionID string) (string, error) {
	if sessionID == "" {
		return "", errors.New("QR PIN creation requires a session ID")
	}
	return c.legyCreateQRPin(ctx, sessionID)
}

// WaitForQRPin makes one 110-second permit-notice poll. PIN timeout must never
// regenerate a QR code: the user may still be looking at phone approval.
func (c *Client) WaitForQRPin(ctx context.Context, sessionID string) error {
	if sessionID == "" {
		return errors.New("QR PIN approval requires a session ID")
	}
	return c.legyWaitForQRPin(ctx, sessionID)
}

// CompleteQRLogin attempts final authentication once per invocation. It does
// not mutate Client.AccessToken or save a session. Orchestration must validate
// the profile, refresh data and exported keys before saving the result.
func (c *Client) CompleteQRLogin(ctx context.Context, sessionID string) (*LoginResult, error) {
	if sessionID == "" {
		return nil, &QRCompleteError{Dispatched: false, Approved: false, err: errors.New("QR final login requires a session ID")}
	}
	return c.legyCompleteQRLogin(ctx, sessionID)
}

func qrIOError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return errors.New("QR request or response transport failed")
}

func (c *Client) qrHTTPClient(wait time.Duration) *http.Client {
	client := http.Client{Timeout: rpcClientTimeout}
	if c.HTTPClient != nil {
		client = *c.HTTPClient
	}
	if wait > 0 {
		client.Timeout = wait + qrLongPollMargin
	} else if client.Timeout <= 0 {
		client.Timeout = rpcClientTimeout
	}
	// A redirect can replay a final POST or leak signed session headers to a
	// different endpoint. Cookies are supplied explicitly, not taken from a jar.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client.Jar = nil
	return &client
}

func parseQREnvelope(method string, status int, body []byte, out any) error {
	var env struct {
		Code *int            `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(body, &env) != nil || env.Code == nil {
		return errors.New("invalid QR response envelope")
	}
	if *env.Code != 0 {
		e := &QRServiceError{Method: method, HTTPStatus: status, Code: *env.Code}
		var data struct {
			StatusCode   int    `json:"statusCode"`
			Code         *int   `json:"code"`
			Reason       string `json:"reason"`
			AlertMessage string `json:"alertMessage"`
		}
		if json.Unmarshal(env.Data, &data) == nil {
			e.ServiceCode = data.Code
			if e.Code == gatewayResponseHTTPError {
				e.StatusCode = data.StatusCode
			}
			reason := sanitizeQRField(data.Reason, 128)
			alert := sanitizeQRField(data.AlertMessage, 256)
			if data.Code != nil || reason != "" || alert != "" {
				e.Detail = &QRError{
					Method:       method,
					HTTPStatus:   status,
					GatewayCode:  *env.Code,
					Code:         data.Code,
					Reason:       reason,
					AlertMessage: alert,
				}
			}
		}
		return e
	}
	// Void responses may be null or an object, but a missing data field is not
	// a successful approval. Typed results must be non-null objects.
	data := bytes.TrimSpace(env.Data)
	if len(data) == 0 || (data[0] != '{' && !bytes.Equal(data, []byte("null"))) {
		return errors.New("invalid QR response data")
	}
	if out != nil && (bytes.Equal(data, []byte("null")) || json.Unmarshal(data, out) != nil) {
		return errors.New("invalid QR response data")
	}
	return nil
}

func sanitizeQRField(raw string, maxBytes int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !utf8.ValidString(trimmed) {
		return ""
	}
	var b strings.Builder
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			continue
		}
		if b.Len()+utf8.RuneLen(r) > maxBytes {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func isQRWrappedExpiry(err error) bool {
	var serviceErr *QRServiceError
	return errors.As(err, &serviceErr) && serviceErr.Code == gatewayResponseHTTPError && serviceErr.StatusCode == http.StatusGone
}

func validateQRPollParams(intervalSec, maxCount int) error {
	if intervalSec <= 0 || intervalSec > qrMaxPollIntervalSec || maxCount <= 0 || maxCount > qrMaxPollCount {
		return errors.New("QR polling parameters are missing or outside supported bounds")
	}
	return nil
}

func qrSleep(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}
