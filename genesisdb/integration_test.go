package genesisdb

// Runs against a live GenesisDB. Skipped unless GENESISDB_URL and
// GENESISDB_AUTH_TOKEN (an administrator token) are set. Writes under
// /sdk-test-go/<run id>.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func integrationClient(t *testing.T) (*Client, string) {
	t.Helper()
	if os.Getenv("GENESISDB_URL") == "" || os.Getenv("GENESISDB_AUTH_TOKEN") == "" {
		t.Skip("GENESISDB_URL and GENESISDB_AUTH_TOKEN not set")
	}
	client, err := New(Config{})
	if err != nil {
		t.Fatal(err)
	}
	return client, fmt.Sprintf("/sdk-test-go/%d", time.Now().UnixNano())
}

func TestIntegration(t *testing.T) {
	db, root := integrationClient(t)
	ctx := context.Background()

	if pong, err := db.Ping(ctx); err != nil || pong != "Pong" {
		t.Fatalf("ping: %q %v", pong, err)
	}

	stored, err := db.Commit(ctx, []NewEvent{
		{Source: "sdk-test", Subject: root + "/customer/1", Type: "sdk.customer-added", Data: map[string]any{"name": "Bruce", "age": 40}},
		{Source: "sdk-test", Subject: root + "/customer/2", Type: "sdk.customer-added", Data: map[string]any{"name": "Selina", "age": 35}},
	})
	if err != nil || len(stored) != 2 || len(stored[0].Hash) != 64 || stored[1].PredecessorHash != stored[0].Hash {
		t.Fatalf("commit: %v %+v", err, stored)
	}

	fetched, err := db.Fetch(ctx, root, nil)
	if err != nil || len(fetched) != 2 {
		t.Fatalf("fetch: %v %d", err, len(fetched))
	}
	bounded, err := db.Fetch(ctx, root, &FetchOptions{LowerBound: stored[0].ID})
	if err != nil || len(bounded) != 1 || bounded[0].ID != stored[1].ID {
		t.Fatalf("bounded fetch: %v %+v", err, bounded)
	}

	var rows []struct{ Name string }
	if err := db.QueryInto(ctx, fmt.Sprintf("STREAM e FROM events WHERE e.subject DESCENDANTS '%s' ORDER BY e.data.age MAP { name: e.data.name }", root), &rows); err != nil || len(rows) != 2 || rows[0].Name != "Selina" {
		t.Fatalf("query: %v %+v", err, rows)
	}
	var counts []int
	if err := db.QueryInto(ctx, fmt.Sprintf("STREAM e FROM events WHERE e.subject DESCENDANTS '%s' MAP COUNT()", root), &counts); err != nil || len(counts) != 1 || counts[0] != 2 {
		t.Fatalf("count: %v %v", err, counts)
	}

	_, err = db.Commit(ctx, []NewEvent{{Source: "sdk-test", Subject: root + "/customer/1", Type: "sdk.noop", Data: map[string]any{}}}, IsSubjectNew(root+"/customer/1"))
	var failed *PreconditionFailedError
	if !errors.As(err, &failed) || failed.Type != "isSubjectNew" {
		t.Fatalf("precondition: %v", err)
	}

	subjects, _ := db.Subjects(ctx)
	types, _ := db.Types(ctx)
	if !contains(subjects, "/sdk-test-go") || !contains(types, "sdk.customer-added") {
		t.Fatalf("catalog: %v %v", subjects, types)
	}

	user := root + "/user/1"
	ref, err := db.Commit(ctx, []NewEvent{{Source: "sdk-test", Subject: user, Type: "sdk.user-added", Data: map[string]any{"email": "bruce@example.com"}, Options: &CommitOptions{StoreDataAsReference: true}}})
	if err != nil || !strings.Contains(string(ref[0].Data), "bruce@example.com") {
		t.Fatalf("reference commit: %v %s", err, ref[0].Data)
	}
	if confirmation, err := db.Erase(ctx, user); err != nil || !strings.HasPrefix(confirmation, "Erased 1 ref data") {
		t.Fatalf("erase: %q %v", confirmation, err)
	}
	after, _ := db.Fetch(ctx, user, nil)
	if string(after[0].Data) != "{}" {
		t.Fatalf("after erase: %s", after[0].Data)
	}
	if _, err := db.Erase(ctx, root+"/customer/1"); !errors.Is(err, ErrUnprocessable) {
		t.Fatalf("erase inline: %v", err)
	}
	if _, err := db.Erase(ctx, root+"/nobody"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("erase unknown: %v", err)
	}

	schemaType := fmt.Sprintf("sdk.schema-%d", time.Now().UnixNano())
	if err := db.RegisterSchema(ctx, schemaType, Schema{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "number"}}, "required": []string{"n"}}); err != nil {
		t.Fatalf("register schema: %v", err)
	}
	if err := db.RegisterSchema(ctx, schemaType, Schema{"type": "object"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate schema: %v", err)
	}
	_, err = db.Commit(ctx, []NewEvent{{Source: "sdk-test", Subject: root + "/s/1", Type: schemaType, Data: map[string]any{"n": "text"}}})
	var typed *Error
	if !errors.As(err, &typed) || typed.Status != 400 {
		t.Fatalf("schema violation: %v", err)
	}

	live := root + "/live"
	subscribeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	received := make(chan string, 4)
	go func() {
		db.Subscribe(subscribeCtx, live, &SubscribeOptions{Interval: 100 * time.Millisecond}, func(event Event) error {
			received <- event.ID
			return nil
		})
	}()
	time.Sleep(300 * time.Millisecond)
	liveStored, err := db.Commit(ctx, []NewEvent{
		{Source: "sdk-test", Subject: live + "/1", Type: "sdk.live", Data: map[string]any{"n": 1}},
		{Source: "sdk-test", Subject: live + "/2", Type: "sdk.live", Data: map[string]any{"n": 2}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range liveStored {
		select {
		case id := <-received:
			if id != expected.ID {
				t.Fatalf("subscribe: got %s want %s", id, expected.ID)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("subscribe: timeout")
		}
	}
	cancel()

	status, err := db.Status(ctx)
	if err != nil || !status.Storage.IsReady || status.Events.Count < 5 {
		t.Fatalf("status: %v %+v", err, status)
	}
	if audit, err := db.Audit(ctx); err != nil || !strings.HasPrefix(audit, "Audit passed") {
		t.Fatalf("audit: %q %v", audit, err)
	}
}

func contains(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}
