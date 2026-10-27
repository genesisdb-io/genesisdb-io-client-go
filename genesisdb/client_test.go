package genesisdb

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const token = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

type recorded struct {
	method, path, auth, body string
}

func newFakeServer(t *testing.T, status int, response string, record *recorded) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if record != nil {
			*record = recorded{method: r.Method, path: r.URL.Path, auth: r.Header.Get("Authorization"), body: string(body)}
		}
		if r.Header.Get("User-Agent") != userAgent {
			t.Errorf("user agent %q", r.Header.Get("User-Agent"))
		}
		w.WriteHeader(status)
		io.WriteString(w, response)
	}))
}

func TestNew(t *testing.T) {
	t.Setenv("GENESISDB_URL", "")
	t.Setenv("GENESISDB_AUTH_TOKEN", "")
	if _, err := New(Config{Token: token}); err == nil || !strings.Contains(err.Error(), "URL missing") {
		t.Fatalf("missing URL: %v", err)
	}
	if _, err := New(Config{URL: "http://x"}); err == nil || !strings.Contains(err.Error(), "token missing") {
		t.Fatalf("missing token: %v", err)
	}
	t.Setenv("GENESISDB_URL", "http://env:8080/")
	t.Setenv("GENESISDB_AUTH_TOKEN", token)
	client, err := New(Config{})
	if err != nil || client.url != "http://env:8080" {
		t.Fatalf("env config: %v %q", err, client.url)
	}
}

func TestCommit(t *testing.T) {
	stored := `{"source":"app","subject":"/a/1","type":"t","id":"id1","hash":"h","data":{"n":1},"time":"2026-01-01T00:00:00Z"}` + "\n\n"
	var record recorded
	server := newFakeServer(t, 200, stored, &record)
	defer server.Close()
	client, _ := New(Config{URL: server.URL, Token: token})
	events, err := client.Commit(context.Background(), []NewEvent{{Source: "app", Subject: "/a/1", Type: "t", Data: map[string]any{"n": 1}}}, IsSubjectNew("/a/1"))
	if err != nil {
		t.Fatal(err)
	}
	if record.path != "/api/v1/commit" || record.auth != "Bearer "+token {
		t.Fatalf("request %+v", record)
	}
	var body map[string]any
	json.Unmarshal([]byte(record.body), &body)
	if body["preconditions"].([]any)[0].(map[string]any)["type"] != "isSubjectNew" {
		t.Fatalf("preconditions: %s", record.body)
	}
	if len(events) != 1 || events[0].ID != "id1" || events[0].Time.Year() != 2026 {
		t.Fatalf("events: %+v", events)
	}
	var data struct{ N int }
	if err := events[0].DataAs(&data); err != nil || data.N != 1 {
		t.Fatalf("DataAs: %v %+v", err, data)
	}
}

func TestCommitOmitsEmptyPreconditions(t *testing.T) {
	var record recorded
	server := newFakeServer(t, 200, "", &record)
	defer server.Close()
	client, _ := New(Config{URL: server.URL, Token: token})
	client.Commit(context.Background(), []NewEvent{{Source: "a", Subject: "/a", Type: "t", Data: map[string]any{}}})
	if strings.Contains(record.body, "preconditions") {
		t.Fatalf("body: %s", record.body)
	}
	if _, err := client.Commit(context.Background(), nil); err == nil {
		t.Fatal("empty batch accepted")
	}
}

func TestFetchOptions(t *testing.T) {
	var record recorded
	server := newFakeServer(t, 200, "", &record)
	defer server.Close()
	client, _ := New(Config{URL: server.URL, Token: token})
	client.Fetch(context.Background(), "/a", nil)
	if record.body != `{"subject":"/a"}` {
		t.Fatalf("no options: %s", record.body)
	}
	client.Fetch(context.Background(), "/a", &FetchOptions{LowerBound: "x", IncludeLowerBoundEvent: true})
	if record.body != `{"options":{"lowerBound":"x","includeLowerBoundEvent":true},"subject":"/a"}` {
		t.Fatalf("with options: %s", record.body)
	}
}

func TestQuery(t *testing.T) {
	server := newFakeServer(t, 200, "{\"a\":1}\n\n{\"a\":2}\n\n", nil)
	defer server.Close()
	client, _ := New(Config{URL: server.URL, Token: token})
	var rows []struct{ A int }
	if err := client.QueryInto(context.Background(), "x", &rows); err != nil || len(rows) != 2 || rows[1].A != 2 {
		t.Fatalf("%v %+v", err, rows)
	}
	server2 := newFakeServer(t, 200, "42\n", nil)
	defer server2.Close()
	client2, _ := New(Config{URL: server2.URL, Token: token})
	var counts []int
	if err := client2.QueryInto(context.Background(), "y", &counts); err != nil || len(counts) != 1 || counts[0] != 42 {
		t.Fatalf("%v %+v", err, counts)
	}
}

func TestCatalog(t *testing.T) {
	server := newFakeServer(t, 200, "{\"subject\":\"/a\"}\n{\"subject\":\"/b\"}\n", nil)
	defer server.Close()
	client, _ := New(Config{URL: server.URL, Token: token})
	subjects, err := client.Subjects(context.Background())
	if err != nil || len(subjects) != 2 || subjects[1] != "/b" {
		t.Fatalf("%v %v", err, subjects)
	}
}

func TestErrors(t *testing.T) {
	cases := []struct {
		status   int
		body     string
		sentinel error
	}{
		{401, "No token provided", ErrUnauthorized},
		{403, "Token does not permit this operation", ErrForbidden},
		{404, "No events found for subject", ErrNotFound},
		{409, "Schema for this type already exists", ErrConflict},
		{422, "no erasable reference data", ErrUnprocessable},
		{503, "store is unhealthy", ErrNotReady},
	}
	for _, c := range cases {
		server := newFakeServer(t, c.status, c.body, nil)
		client, _ := New(Config{URL: server.URL, Token: token})
		_, err := client.Fetch(context.Background(), "/a", nil)
		server.Close()
		if !errors.Is(err, c.sentinel) {
			t.Errorf("%d: errors.Is false: %v", c.status, err)
		}
		var typed *Error
		if !errors.As(err, &typed) || typed.Status != c.status || typed.Body != c.body || typed.Operation != "fetch" {
			t.Errorf("%d: errors.As: %+v", c.status, typed)
		}
	}
}

func TestPreconditionFailed(t *testing.T) {
	server := newFakeServer(t, 412, `{"type":"isSubjectNew","message":"subject /a already has events"}`, nil)
	defer server.Close()
	client, _ := New(Config{URL: server.URL, Token: token})
	_, err := client.Commit(context.Background(), []NewEvent{{Source: "a", Subject: "/a", Type: "t", Data: map[string]any{}}})
	var failed *PreconditionFailedError
	if !errors.As(err, &failed) {
		t.Fatalf("not a PreconditionFailedError: %v", err)
	}
	if failed.Type != "isSubjectNew" || !strings.Contains(failed.Reason, "already has events") || failed.Response.Status != 412 {
		t.Fatalf("%+v", failed)
	}
	if !errors.Is(err, ErrPreconditionFailed) {
		t.Fatal("errors.Is ErrPreconditionFailed false")
	}
}

func TestSubscribe(t *testing.T) {
	sse := "data: {\"id\":\"1\"}\n\ndata: {\"payload\":\"\"}\n\ndata: {\"id\":\"2\"}\n\nevent: error\ndata: {\"error\":\"ended\"}\n\n"
	var record recorded
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		record = recorded{body: string(body)}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, sse)
	}))
	defer server.Close()
	client, _ := New(Config{URL: server.URL, Token: token})
	var ids []string
	err := client.Subscribe(context.Background(), "/a", &SubscribeOptions{Interval: 500 * time.Millisecond, FetchOptions: FetchOptions{LowerBound: "x"}}, func(event Event) error {
		ids = append(ids, event.ID)
		return nil
	})
	if record.body != `{"interval":0.5,"options":{"lowerBound":"x"},"subject":"/a"}` {
		t.Fatalf("body: %s", record.body)
	}
	if len(ids) != 2 || ids[0] != "1" || ids[1] != "2" {
		t.Fatalf("ids: %v", ids)
	}
	var typed *Error
	if !errors.As(err, &typed) || typed.Body != "ended" {
		t.Fatalf("stream error: %v", err)
	}
}

func TestSubscribeStopsOnHandlerError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "data: {\"id\":\"1\"}\n\ndata: {\"id\":\"2\"}\n\n")
	}))
	defer server.Close()
	client, _ := New(Config{URL: server.URL, Token: token})
	stop := errors.New("stop")
	count := 0
	err := client.Subscribe(context.Background(), "/a", nil, func(Event) error { count++; return stop })
	if err != stop || count != 1 {
		t.Fatalf("%v %d", err, count)
	}
}
