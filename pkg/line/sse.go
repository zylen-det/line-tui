package line

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

const (
	SSEEventOpen          = "open"
	SSEEventPing          = "ping"
	SSEEventReconnect     = "reconnect"
	SSEEventTalkException = "talkException"
)

// NewSSETalkException wraps a sync talkException payload in LINE's standard
// 10051 RESPONSE_ERROR envelope so auth/logout/refresh classifiers treat it
// identically to RPC TalkExceptions without exposing raw server bodies.
func NewSSETalkException(data string) error {
	trimmed := strings.TrimSpace(data)
	if trimmed != "" {
		var existing struct {
			Code int             `json:"code"`
			Data json.RawMessage `json:"data"`
		}
		if json.Unmarshal([]byte(trimmed), &existing) == nil && existing.Code == 10051 && len(existing.Data) > 0 {
			return &ResponseError{Status: http.StatusOK, code: 10051, body: trimmed}
		}
	}

	var rawMap map[string]any
	if trimmed != "" && json.Unmarshal([]byte(trimmed), &rawMap) == nil && rawMap != nil {
		if name, ok := rawMap["name"].(string); !ok || strings.TrimSpace(name) == "" {
			rawMap["name"] = "TalkException"
		}
	} else {
		rawMap = map[string]any{
			"name":   "TalkException",
			"reason": trimmed,
		}
	}
	payload, err := json.Marshal(struct {
		Code    int            `json:"code"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	}{
		Code:    10051,
		Message: "RESPONSE_ERROR",
		Data:    rawMap,
	})
	if err != nil {
		return &ResponseError{Status: http.StatusOK, code: 10051}
	}
	return &ResponseError{Status: http.StatusOK, code: 10051, body: string(payload)}
}

// ListenSSE connects to the LEGY event stream and blocks.
func (c *Client) ListenSSE(ctx context.Context, localRev int64, callback func(event, data string)) error {
	return c.legyListen(ctx, localRev, callback)
}
