package httpUtils

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMakeRequestRedactsURLInError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
	}))
	defer server.Close()

	err := MakeRequest(RequestOptions{
		Method: MethodGet,
		URL:    server.URL + "/search?api_key=secret123&q=test",
		Client: NewHTTPClientWithTimeout(50 * time.Millisecond),
	})
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if strings.Contains(err.Error(), "secret123") {
		t.Fatalf("error leaks API key: %v", err)
	}
	if !strings.Contains(err.Error(), "api_key=[REDACTED]") {
		t.Fatalf("error does not contain redacted URL: %v", err)
	}
}
