package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const testToken = "bbr_printer_test"

// newTestAPI starts a local server that answers with handler, and returns a client pointed at it.
// The server is stopped when the test ends.
func newTestAPI(t *testing.T, timeout time.Duration, handler http.HandlerFunc) *API {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return newAPI(APIConfig{BaseURL: srv.URL, Token: testToken, Timeout: timeout})
}

// checkRequest fails the test if r isn't the expected method and path, or lacks the token.
func checkRequest(t *testing.T, r *http.Request, method, path string) {
	t.Helper()
	if r.Method != method {
		t.Errorf("method = %s, want %s", r.Method, method)
	}
	if r.URL.Path != path {
		t.Errorf("path = %s, want %s", r.URL.Path, path)
	}
	if got := r.Header.Get("Authorization"); got != "Bearer "+testToken {
		t.Errorf("Authorization = %q, want %q", got, "Bearer "+testToken)
	}
}

// readBody returns the request's body as a string.
func readBody(t *testing.T, r *http.Request) string {
	t.Helper()
	data, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatalf("reading request body: %v", err)
	}
	return string(data)
}

// asAPIError returns err as an *APIError, or fails the test.
func asAPIError(t *testing.T, err error) *APIError {
	t.Helper()
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error = %v (%T), want an *APIError", err, err)
	}
	return apiErr
}

func TestClaimNextMessage(t *testing.T) {
	api := newTestAPI(t, time.Second, func(w http.ResponseWriter, r *http.Request) {
		checkRequest(t, r, http.MethodPost, "/api/v1/printer/messages/oldest/claim")
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"abc","sequence_number":42,"image":"aGk=","other_field":true}`)
	})

	msg, err := api.ClaimNextMessage()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if msg == nil {
		t.Fatal("message is nil")
	}
	if msg.ID != "abc" || msg.SequenceNumber != 42 || string(msg.Image) != "hi" {
		t.Errorf("message = %+v, want ID abc, SequenceNumber 42, Image \"hi\"", msg)
	}
}

func TestClaimNextMessageEmptyQueue(t *testing.T) {
	api := newTestAPI(t, time.Second, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	msg, err := api.ClaimNextMessage()
	if err != nil || msg != nil {
		t.Fatalf("got %v, %v; want nil, nil", msg, err)
	}
}

func TestHeartbeat(t *testing.T) {
	tests := []struct {
		problem string
		want    string // request body
	}{
		{problem: "", want: `{"error":null}`},
		{problem: "paper out", want: `{"error":"paper out"}`},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			api := newTestAPI(t, time.Second, func(w http.ResponseWriter, r *http.Request) {
				checkRequest(t, r, http.MethodPost, "/api/v1/printer/heartbeat")
				if got := readBody(t, r); got != tt.want {
					t.Errorf("body = %s, want %s", got, tt.want)
				}
				w.WriteHeader(http.StatusNoContent)
			})

			if err := api.Heartbeat(tt.problem); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestMarkMessageAsPrinted(t *testing.T) {
	api := newTestAPI(t, time.Second, func(w http.ResponseWriter, r *http.Request) {
		checkRequest(t, r, http.MethodPatch, "/api/v1/printer/messages/abc/printed")
		io.WriteString(w, `{"id":"abc"}`)
	})

	if err := api.MarkMessageAsPrinted("abc"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestMarkMessageAsFailed(t *testing.T) {
	api := newTestAPI(t, time.Second, func(w http.ResponseWriter, r *http.Request) {
		checkRequest(t, r, http.MethodPatch, "/api/v1/printer/messages/abc/failed")
		if got := readBody(t, r); got != `{"error":"cover open"}` {
			t.Errorf("body = %s", got)
		}
		io.WriteString(w, `{"id":"abc"}`)
	})

	if err := api.MarkMessageAsFailed("abc", "cover open"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestTruncateReason(t *testing.T) {
	long := strings.Repeat("é", 300) // 2 bytes each: cutting bytes would split one in half
	got := truncateReason(long, maxReasonLength)
	if n := utf8.RuneCountInString(got); n != maxReasonLength {
		t.Errorf("length = %d characters, want %d", n, maxReasonLength)
	}
	if !utf8.ValidString(got) {
		t.Error("result is not valid UTF-8")
	}
	if got := truncateReason("short", maxReasonLength); got != "short" {
		t.Errorf("short reason changed to %q", got)
	}
}

func TestErrorFromServer(t *testing.T) {
	api := newTestAPI(t, time.Second, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"error":"message is not claimed"}`)
	})

	apiErr := asAPIError(t, api.MarkMessageAsPrinted("abc"))
	if apiErr.StatusCode != http.StatusConflict || apiErr.Message != "message is not claimed" {
		t.Errorf("error = %+v, want 409 with the server's message", apiErr)
	}
}

func TestErrorFromHTMLPage(t *testing.T) {
	api := newTestAPI(t, time.Second, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, "<html><body>Cloudflare says no</body></html>")
	})

	_, err := api.ClaimNextMessage()
	apiErr := asAPIError(t, err)
	if apiErr.StatusCode != http.StatusInternalServerError || apiErr.Message != "500 Internal Server Error" {
		t.Errorf("error = %+v, want 500 with the status text", apiErr)
	}
}

func TestRedirectIsAnError(t *testing.T) {
	api := newTestAPI(t, time.Second, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			t.Error("the client followed the redirect")
		}
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	})

	_, err := api.ClaimNextMessage()
	if apiErr := asAPIError(t, err); apiErr.StatusCode != http.StatusFound {
		t.Errorf("status = %d, want 302", apiErr.StatusCode)
	}
}

func TestHTMLWithStatus200(t *testing.T) {
	// e.g. a Wi-Fi login page that answers every request
	api := newTestAPI(t, time.Second, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "<html>Please log in</html>")
	})

	msg, err := api.ClaimNextMessage()
	if err == nil {
		t.Fatalf("no error, got message %+v", msg)
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		t.Errorf("error = %v, want a decoding error, not an *APIError", err)
	}
}

func TestTimeout(t *testing.T) {
	release := make(chan struct{})
	api := newTestAPI(t, 50*time.Millisecond, func(w http.ResponseWriter, r *http.Request) {
		<-release // never answer before the test ends
	})
	// Cleanups run last-registered first: this unblocks the handler before the server stops.
	t.Cleanup(func() { close(release) })

	start := time.Now()
	err := api.Heartbeat("")
	if err == nil {
		t.Fatal("no error, want a timeout")
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		t.Errorf("error = %v, want a network error, not an *APIError", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("took %v, the timeout is 50ms", elapsed)
	}
}

func TestServerUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close() // nothing listens at this address any more
	api := newAPI(APIConfig{BaseURL: srv.URL, Token: testToken, Timeout: time.Second})

	err := api.Heartbeat("")
	if err == nil {
		t.Fatal("no error, want a connection error")
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		t.Errorf("error = %v, want a network error, not an *APIError", err)
	}
}
