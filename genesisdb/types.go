package genesisdb

import (
	"encoding/json"
	"time"
)

// Event is an event as stored and returned by GenesisDB. The JSON field names
// are the CloudEvents attributes.
type Event struct {
	Source          string          `json:"source"`
	Tags            string          `json:"tags,omitempty"`
	Subject         string          `json:"subject"`
	Type            string          `json:"type"`
	SpecVersion     string          `json:"specversion"`
	ID              string          `json:"id"`
	Time            time.Time       `json:"time"`
	DataContentType string          `json:"datacontenttype"`
	PredecessorHash string          `json:"predecessorhash"`
	Data            json.RawMessage `json:"data"`
	Hash            string          `json:"hash"`
}

// DataAs decodes the payload into v.
func (e *Event) DataAs(v any) error {
	return json.Unmarshal(e.Data, v)
}

// NewEvent is an event to commit. ID, time, hashes and the remaining
// CloudEvents attributes are assigned by the server.
type NewEvent struct {
	Source string `json:"source"`
	// Subject must start with "/". A single segment such as "/customer" gets a
	// generated ID appended.
	Subject string `json:"subject"`
	Type    string `json:"type"`
	// Data is a JSON object: a json.RawMessage, a map, or any struct that
	// encodes to an object.
	Data    any            `json:"data"`
	Options *CommitOptions `json:"options,omitempty"`
	Tags    string         `json:"tags,omitempty"` // JSON-encoded array of tokens.
}

// CommitOptions are per-event options for a commit.
type CommitOptions struct {
	// StoreDataAsReference stores the payload as reference data, so it can be
	// erased later without breaking the hash chain.
	StoreDataAsReference bool `json:"storeDataAsReference,omitempty"`
}

// Precondition is checked atomically with a commit. Build one with
// IsSubjectNew, IsSubjectExisting, HasTags or IsQueryResultTrue.
type Precondition struct {
	Type    string         `json:"type"`
	Payload map[string]any `json:"payload"`
}

// IsSubjectNew holds when neither the subject nor a descendant has events.
func IsSubjectNew(subject string) Precondition {
	return Precondition{Type: "isSubjectNew", Payload: map[string]any{"subject": subject}}
}

// IsSubjectExisting holds when the subject or a descendant has events.
func IsSubjectExisting(subject string) Precondition {
	return Precondition{Type: "isSubjectExisting", Payload: map[string]any{"subject": subject}}
}

// HasTags requires every tag on one previously committed event.
func HasTags(tags ...string) Precondition {
	return Precondition{Type: "hasTags", Payload: map[string]any{"tags": append([]string{}, tags...)}}
}

// IsQueryResultTrue holds when the GDBQL query result is true.
func IsQueryResultTrue(query string) Precondition {
	return Precondition{Type: "isQueryResultTrue", Payload: map[string]any{"query": query}}
}

// FetchOptions narrow a fetch or a subscription. Bounds are event IDs.
type FetchOptions struct {
	// LowerBound skips every event before this ID. An ID that does not occur
	// below the subject yields an empty result.
	LowerBound             string `json:"lowerBound,omitempty"`
	IncludeLowerBoundEvent bool   `json:"includeLowerBoundEvent,omitempty"`
	// UpperBound stops at this ID.
	UpperBound             string `json:"upperBound,omitempty"`
	IncludeUpperBoundEvent bool   `json:"includeUpperBoundEvent,omitempty"`
	// LatestByEventType returns only the newest event of this type below the
	// subject. Ignored by subscriptions.
	LatestByEventType string `json:"latestByEventType,omitempty"`
}

func (o *FetchOptions) isEmpty() bool {
	return o == nil || *o == FetchOptions{}
}

// SubscribeOptions configure a subscription.
type SubscribeOptions struct {
	FetchOptions
	// Interval is the poll interval. Zero uses the server default of one
	// second. Clamped by the server to 100 ms .. 24 h.
	Interval time.Duration
}

// Schema is a JSON schema in the subset GenesisDB validates.
type Schema map[string]any

// RegisteredSchema is one entry of the schema list.
type RegisteredSchema struct {
	Type   string `json:"type"`
	Schema Schema `json:"schema"`
}

// Status is the body of GET /api/v2/status.
type Status struct {
	Engine struct {
		Version string `json:"version"`
		Channel string `json:"channel"`
	} `json:"engine"`
	System struct {
		OS   string `json:"os"`
		Arch string `json:"arch"`
		CPU  struct {
			AvailableCores int64 `json:"availableCores"`
			UsedCores      int64 `json:"usedCores"`
		} `json:"cpu"`
		Memory struct {
			Total     uint64 `json:"total"`
			Used      uint64 `json:"used"`
			Available uint64 `json:"available"`
		} `json:"memory"`
		Storage struct {
			Max       int64 `json:"max"`
			Used      int64 `json:"used"`
			Available int64 `json:"available"`
		} `json:"storage"`
	} `json:"system"`
	Events struct {
		Count       int   `json:"count"`
		Subjects    int   `json:"subjects"`
		Types       int   `json:"types"`
		StorageSize int64 `json:"storageSize"`
	} `json:"events"`
	Storage struct {
		Format  string `json:"storageFormat"`
		IsReady bool   `json:"ready"`
	} `json:"storage"`
}
