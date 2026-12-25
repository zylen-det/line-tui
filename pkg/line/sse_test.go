package line

import (
	"strings"
	"testing"
)

func TestNewSSETalkExceptionClassificationAndRedaction(t *testing.T) {
	refreshErr := NewSSETalkException(`{"code":119,"reason":"MUST_REFRESH_V3_TOKEN","secret":"leak-me"}`)
	if !IsRefreshRequired(refreshErr) || !IsAuthError(refreshErr) || IsLoggedOut(refreshErr) {
		t.Fatalf("refresh talkException misclassified: %v", refreshErr)
	}
	if strings.Contains(refreshErr.Error(), "leak-me") {
		t.Fatalf("talkException leaked body: %v", refreshErr)
	}

	logoutErr := NewSSETalkException(`{"code":8,"reason":"V3_TOKEN_CLIENT_LOGGED_OUT","secret":"leak-me"}`)
	if !IsLoggedOut(logoutErr) || !IsAuthError(logoutErr) {
		t.Fatalf("logout talkException misclassified: %v", logoutErr)
	}
	if strings.Contains(logoutErr.Error(), "leak-me") {
		t.Fatalf("logout talkException leaked body: %v", logoutErr)
	}

	wrappedErr := NewSSETalkException(`{"code":10051,"message":"RESPONSE_ERROR","data":{"name":"TalkException","code":8,"reason":"AUTHENTICATION_FAILED"}}`)
	if !IsLoggedOut(wrappedErr) || !IsAuthError(wrappedErr) {
		t.Fatalf("already-wrapped talkException misclassified: %v", wrappedErr)
	}

	nonAuthErr := NewSSETalkException(`{"code":99,"reason":"temporary"}`)
	if IsAuthError(nonAuthErr) || IsLoggedOut(nonAuthErr) || IsRefreshRequired(nonAuthErr) {
		t.Fatalf("non-auth talkException misclassified as auth: %v", nonAuthErr)
	}

	plainErr := NewSSETalkException("raw-secret-text")
	if strings.Contains(plainErr.Error(), "raw-secret-text") {
		t.Fatalf("plain talkException leaked body: %v", plainErr)
	}
}
