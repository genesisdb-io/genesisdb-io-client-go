// Package genesisdb is the official Go client for GenesisDB, the open source
// event sourcing database. It depends on the standard library only.
//
//	db, err := genesisdb.New(genesisdb.Config{URL: "http://localhost:8080", Token: token})
//	stored, err := db.Commit(ctx, []genesisdb.NewEvent{{Source: "app", Subject: "/customer/1", Type: "customer.created", Data: map[string]any{"name": "Bruce"}}})
//	events, err := db.Fetch(ctx, "/customer", nil)
//
// Every method returns *Error (or *PreconditionFailedError) for a non-2xx
// answer. Use errors.Is with the Err* sentinels or errors.As.
package genesisdb

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const userAgent = "genesisdb-go/2"

// Config connects a Client. URL and Token fall back to the environment
// variables GENESISDB_URL and GENESISDB_AUTH_TOKEN.
type Config struct {
	// URL is the base URL of the server, for example http://localhost:8080.
	URL string
	// Token is the administrator, writer or reader token.
	Token string
	// HTTPClient is used for every request. Defaults to a client with a 30
	// second timeout for non-streaming calls. Subscriptions use a separate
	// client without a timeout.
	HTTPClient *http.Client
}

// Client talks to one GenesisDB server. It is safe for concurrent use.
type Client struct {
	url       string
	token     string
	http      *http.Client
	streaming *http.Client
}

// New returns a client. It does not contact the server.
func New(config Config) (*Client, error) {
	url := config.URL
	if url == "" {
		url = os.Getenv("GENESISDB_URL")
	}
	token := config.Token
	if token == "" {
		token = os.Getenv("GENESISDB_AUTH_TOKEN")
	}
	if url == "" {
		return nil, errors.New("genesisdb: URL missing, set Config.URL or GENESISDB_URL")
	}
	if token == "" {
		return nil, errors.New("genesisdb: token missing, set Config.Token or GENESISDB_AUTH_TOKEN")
	}
	client := config.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	streaming := &http.Client{Transport: client.Transport}
	return &Client{url: strings.TrimRight(url, "/"), token: token, http: client, streaming: streaming}, nil
}

// Health and status

// Ping is the liveness check. It needs no token on the server. Returns "Pong".
func (c *Client) Ping(ctx context.Context) (string, error) {
	return c.text(ctx, http.MethodGet, "/api/v2/ping", nil, "ping")
}

// Status returns engine version, host, event counts, storage format and readiness.
func (c *Client) Status(ctx context.Context) (*Status, error) {
	var status Status
	if err := c.decodeJSON(ctx, http.MethodGet, "/api/v2/status", nil, "status", &status); err != nil {
		return nil, err
	}
	return &status, nil
}

// Audit verifies the hash chain of the whole store. Administrator token.
// Returns the audit text, which starts with "Audit passed" on success.
func (c *Client) Audit(ctx context.Context) (string, error) {
	return c.text(ctx, http.MethodGet, "/api/v2/admin/audit", nil, "audit")
}

// Events

// Commit appends events atomically after checking the preconditions. It
// returns the stored events with ID, time and hashes. A failed precondition
// returns *PreconditionFailedError and writes nothing.
func (c *Client) Commit(ctx context.Context, events []NewEvent, preconditions ...Precondition) ([]Event, error) {
	if len(events) == 0 {
		return nil, errors.New("genesisdb: commit requires at least one event")
	}
	body := map[string]any{"events": events}
	if len(preconditions) > 0 {
		body["preconditions"] = preconditions
	}
	var stored []Event
	err := c.decodeNDJSON(ctx, http.MethodPost, "/api/v2/commit", body, "commit", func(line []byte) error {
		var event Event
		if err := json.Unmarshal(line, &event); err != nil {
			return err
		}
		stored = append(stored, event)
		return nil
	})
	return stored, err
}

// Fetch returns the events of a subject and all of its descendants, in
// commit order. options may be nil.
func (c *Client) Fetch(ctx context.Context, subject string, options *FetchOptions) ([]Event, error) {
	body := map[string]any{"subject": subject}
	if !options.isEmpty() {
		body["options"] = options
	}
	events := []Event{}
	err := c.decodeNDJSON(ctx, http.MethodPost, "/api/v2/fetch", body, "fetch", func(line []byte) error {
		var event Event
		if err := json.Unmarshal(line, &event); err != nil {
			return err
		}
		events = append(events, event)
		return nil
	})
	return events, err
}

// Subscribe delivers the events of a subject and its descendants: the existing
// history first, then new events as they are committed. It calls handle for
// every event and returns when ctx is done, when handle returns an error, or
// when the server ends the stream. A stream the server ends with an error
// returns that error. options may be nil.
func (c *Client) Subscribe(ctx context.Context, subject string, options *SubscribeOptions, handle func(Event) error) error {
	body := map[string]any{"subject": subject}
	if options != nil {
		if options.Interval > 0 {
			body["interval"] = options.Interval.Seconds()
		}
		if !options.FetchOptions.isEmpty() {
			body["options"] = options.FetchOptions
		}
	}
	request, err := c.newRequest(ctx, http.MethodPost, "/api/v2/subscribe", body)
	if err != nil {
		return err
	}
	response, err := c.streaming.Do(request)
	if err != nil {
		return fmt.Errorf("genesisdb subscribe: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(response.Body, 64*1024))
		return errorForResponse("subscribe", response.StatusCode, raw)
	}
	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	eventName := ""
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		switch {
		case strings.HasPrefix(line, "event: "):
			eventName = strings.TrimSpace(line[7:])
			continue
		case !strings.HasPrefix(line, "data: "):
			eventName = ""
			continue
		}
		payload := []byte(line[6:])
		if eventName == "error" {
			var parsed struct {
				Error string `json:"error"`
			}
			message := string(payload)
			if json.Unmarshal(payload, &parsed) == nil && parsed.Error != "" {
				message = parsed.Error
			}
			return &Error{Operation: "subscribe", Status: http.StatusOK, Body: message}
		}
		eventName = ""
		if bytes.Equal(bytes.TrimSpace(payload), []byte(`{"payload":""}`)) {
			continue // heartbeat
		}
		var event Event
		if err := json.Unmarshal(payload, &event); err != nil {
			return fmt.Errorf("genesisdb subscribe: invalid event: %w", err)
		}
		if err := handle(event); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		return fmt.Errorf("genesisdb subscribe: %w", err)
	}
	return ctx.Err()
}

// Query runs a GDBQL query and returns the result rows as raw JSON, one per
// row. A bare aggregate returns one row holding the value.
func (c *Client) Query(ctx context.Context, query string) ([]json.RawMessage, error) {
	rows := []json.RawMessage{}
	err := c.decodeNDJSON(ctx, http.MethodPost, "/api/v2/query", map[string]any{"query": query}, "query", func(line []byte) error {
		rows = append(rows, append(json.RawMessage(nil), line...))
		return nil
	})
	return rows, err
}

// QueryInto runs a GDBQL query and decodes every row into an element of
// target, which must be a pointer to a slice.
func (c *Client) QueryInto(ctx context.Context, query string, target any) error {
	rows, err := c.Query(ctx, query)
	if err != nil {
		return err
	}
	var array bytes.Buffer
	array.WriteByte('[')
	for position, row := range rows {
		if position > 0 {
			array.WriteByte(',')
		}
		array.Write(row)
	}
	array.WriteByte(']')
	return json.Unmarshal(array.Bytes(), target)
}

// Subjects returns the distinct top level subjects, sorted.
func (c *Client) Subjects(ctx context.Context) ([]string, error) {
	return c.catalog(ctx, "/api/v2/subjects", "subjects", "subject")
}

// Types returns the distinct event types, sorted.
func (c *Client) Types(ctx context.Context) ([]string, error) {
	return c.catalog(ctx, "/api/v2/types", "types", "type")
}

func (c *Client) catalog(ctx context.Context, path, operation, field string) ([]string, error) {
	values := []string{}
	err := c.decodeNDJSON(ctx, http.MethodGet, path, nil, operation, func(line []byte) error {
		var row map[string]string
		if err := json.Unmarshal(line, &row); err != nil {
			return err
		}
		values = append(values, row[field])
		return nil
	})
	return values, err
}

// Schemas

// RegisterSchema registers a schema for an event type. A type that already has
// one returns an error matching ErrConflict. Administrator token.
func (c *Client) RegisterSchema(ctx context.Context, eventType string, schema Schema) error {
	_, err := c.text(ctx, http.MethodPost, "/api/v2/schemas", map[string]any{"type": eventType, "schema": schema}, "registerSchema")
	return err
}

// Schemas returns every registered schema.
func (c *Client) Schemas(ctx context.Context) ([]RegisteredSchema, error) {
	schemas := []RegisteredSchema{}
	err := c.decodeNDJSON(ctx, http.MethodGet, "/api/v2/schemas", nil, "schemas", func(line []byte) error {
		var schema RegisteredSchema
		if err := json.Unmarshal(line, &schema); err != nil {
			return err
		}
		schemas = append(schemas, schema)
		return nil
	})
	return schemas, err
}

// Administration

// Erase replaces every reference payload below subject with {}. Inline event
// data is immutable and stays. A subject without events returns ErrNotFound,
// one without reference payloads ErrUnprocessable. Administrator token.
// Returns the server's confirmation text.
func (c *Client) Erase(ctx context.Context, subject string) (string, error) {
	return c.text(ctx, http.MethodPost, "/api/v2/admin/erase", map[string]any{"subject": subject}, "erase")
}

// Transport

func (c *Client) newRequest(ctx context.Context, method, path string, body any) (*http.Request, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("genesisdb: encode request: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.url+path, reader)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	request.Header.Set("User-Agent", userAgent)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	return request, nil
}

func (c *Client) raw(ctx context.Context, method, path string, body any, operation string) ([]byte, error) {
	request, err := c.newRequest(ctx, method, path, body)
	if err != nil {
		return nil, err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, fmt.Errorf("genesisdb %s: %w", operation, err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, fmt.Errorf("genesisdb %s: read response: %w", operation, err)
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return nil, errorForResponse(operation, response.StatusCode, data)
	}
	return data, nil
}

func (c *Client) text(ctx context.Context, method, path string, body any, operation string) (string, error) {
	data, err := c.raw(ctx, method, path, body, operation)
	return string(data), err
}

func (c *Client) decodeJSON(ctx context.Context, method, path string, body any, operation string, target any) error {
	data, err := c.raw(ctx, method, path, body, operation)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, target); err != nil {
		return fmt.Errorf("genesisdb %s: decode response: %w", operation, err)
	}
	return nil
}

func (c *Client) decodeNDJSON(ctx context.Context, method, path string, body any, operation string, visit func(line []byte) error) error {
	data, err := c.raw(ctx, method, path, body, operation)
	if err != nil {
		return err
	}
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		if err := visit(line); err != nil {
			return fmt.Errorf("genesisdb %s: decode response: %w", operation, err)
		}
	}
	return nil
}
