package httpx

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// Call is one outgoing call as the transport saw it, already redacted.
type Call struct {
	APIName string
	// RequestID is the X-Request-ID sent to the API.
	RequestID string
	Start     time.Time
	// Duration is time-to-headers, like the logged duration.
	Duration        time.Duration
	Method          string
	Host            string
	Path            string
	Query           url.Values
	RequestHeaders  http.Header
	Request         Body
	StatusCode      int
	ResponseHeaders http.Header
	Response        Body
	Err             string
}

// Body is a redacted body; Content is nil for binary bodies, and only a prefix of the body when Truncated.
type Body struct {
	ContentType string
	Content     []byte
	// Size counts the bytes that went over the wire, captured or not.
	Size      int64
	Truncated bool
	Binary    bool
}

// Recorder receives every call once its response body is closed. Record runs on the goroutine that closes the body
// and must not block it: hand slow work (database, object storage) to a queue. Record owns the Call.
type Recorder interface {
	Record(ctx context.Context, call Call)
}

// RecorderFunc adapts a function to a Recorder.
type RecorderFunc func(ctx context.Context, call Call)

func (f RecorderFunc) Record(ctx context.Context, call Call) { f(ctx, call) }

// BodyKeyFunc returns the key prefix under which the sink stores the bodies of call; "request" and "response" are appended.
type BodyKeyFunc func(ctx context.Context, call Call) string

func defaultBodyKey(_ context.Context, call Call) string {
	return call.Start.UTC().Format("2006-01-02") + "/" + call.APIName + "/" + call.RequestID + "/"
}

func recordedBody(h http.Header, b loggedBody) Body {
	return Body{
		ContentType: h.Get("Content-Type"),
		Content:     append([]byte(nil), b.body...),
		Size:        b.size,
		Truncated:   b.captureCut,
		Binary:      b.placeholder != "",
	}
}
