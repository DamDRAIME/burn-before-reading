package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// maxReasonLength is how much of a failure reason the server keeps.
// Cutting it here also keeps the request under the server's 16 KB body limit.
const maxReasonLength = 250

// Message is a claimed message, ready to print.
type Message struct {
	ID             string `json:"id"`
	SequenceNumber int64  `json:"sequence_number"`
	Image          []byte `json:"image"`
}

// APIError is a response with an error status. A network failure is any other error.
type APIError struct {
	StatusCode int
	Message    string
}

func (e *APIError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Message) }

// API talks to the server on behalf of one printer.
type API struct {
	baseURL string
	token   string
	client  *http.Client
}

// newAPI returns a client for the server at cfg.BaseURL (without /api/v1), using cfg.Token.
// cfg.Timeout limits each request, body included.
func newAPI(cfg APIConfig) *API {
	return &API{
		baseURL: cfg.BaseURL,
		token:   cfg.Token,
		client:  newHTTPClient(cfg.Timeout),
	}
}

// ClaimNextMessage claims the oldest message in the printer's queue.
// It returns nil, nil when there is nothing to print.
func (api *API) ClaimNextMessage() (*Message, error) {
	var msg Message
	statusCode, err := api.do("POST", "/messages/oldest/claim", nil, &msg)
	if err != nil {
		return nil, err
	}
	if statusCode == http.StatusNoContent {
		return nil, nil
	}
	return &msg, nil
}

// Heartbeat tells the server the printer is online. problem is shown on the website;
// "" means everything is fine.
func (api *API) Heartbeat(problem string) error {
	body := map[string]any{"error": nil}
	if problem != "" {
		body["error"] = problem
	}
	_, err := api.do(http.MethodPost, "/heartbeat", body, nil)
	return err
}

// MarkMessageAsPrinted reports that the claimed message came out on paper.
func (api *API) MarkMessageAsPrinted(id string) error {
	_, err := api.do(http.MethodPatch, "/messages/"+id+"/printed", nil, nil)
	return err
}

// MarkMessageAsFailed reports that the claimed message could not be printed, and why.
// The reason is cut to maxReasonLength characters.
func (api *API) MarkMessageAsFailed(id, reason string) error {
	body := map[string]any{"error": truncateReason(reason, maxReasonLength)}
	_, err := api.do(http.MethodPatch, "/messages/"+id+"/failed", body, nil)
	return err
}

// do sends a request to path, under /api/v1/printer, and returns the response's status code.
// body, when not nil, is sent as JSON; out, when not nil, receives the JSON of a 200 response.
// A status of 300 or more returns an *APIError; a network failure returns any other error.
func (api *API) do(method, path string, body, out any) (int, error) {
	var reader io.Reader // nil = no body
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		reader = bytes.NewReader(data)
	}

	req, err := http.NewRequest(method, api.baseURL+"/api/v1/printer"+path, reader)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+api.token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := api.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, err
	}

	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		message := resp.Status
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			message = e.Error
		}
		return resp.StatusCode, &APIError{
			StatusCode: resp.StatusCode,
			Message:    message,
		}
	}

	if resp.StatusCode == http.StatusOK && out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			// e.g. a Wi-Fi login page answering 200 with HTML
			return resp.StatusCode, fmt.Errorf("%s %s: decoding reply: %w", method, path, err)
		}
	}
	return resp.StatusCode, nil
}

// newHTTPClient returns a client that recovers from network outages: see PLAN.md, step 1.
func newHTTPClient(timeout time.Duration) *http.Client {
	// Not a clone of http.DefaultTransport: the clone still offers HTTP/2 to the server, then can't read the reply.
	t := &http.Transport{TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 90 * time.Second}
	t.Protocols = new(http.Protocols)
	t.Protocols.SetHTTP1(true) // not HTTP/2
	return &http.Client{
		Transport: t,
		Timeout:   timeout, // the whole request, body included
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse // a redirect would turn our POST into a GET: treat as an error
		},
	}
}

// truncateReason cuts reason to at most length characters (runes, not bytes).
func truncateReason(reason string, length int) string {
	if r := []rune(reason); len(r) > length {
		return string(r[:length])
	}
	return reason
}
