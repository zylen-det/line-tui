package line

import (
	"context"
	"errors"
	"testing"
)

func TestRefreshCodeBoundariesAndUnrelatedFailures(t *testing.T) {
	for _, body := range []string{`{"code":1190}`, `{"code":11900}`, `{"code":10051}`, `{"code":10051,"data":{"name":"TalkException","code":10}}`} {
		if IsAuthError(errors.New(body)) {
			t.Fatal("unrelated failure classified as authentication")
		}
	}
	if !IsRefreshRequired(errors.New("{\n\"code\" \t: 119\n}")) {
		t.Fatal("whitespace prevented refresh detection")
	}
}

func TestHTTPClientTimeoutCanRetryRefresh(t *testing.T) {
	// http.Client's own timeout wraps DeadlineExceeded, even while the command
	// context is still active. Manager checks command cancellation separately.
	if !IsTransientError(context.DeadlineExceeded) {
		t.Fatal("transport timeout was not retryable")
	}
}
