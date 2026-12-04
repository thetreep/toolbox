package httpx

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/thetreep/toolbox/logger"
)

type fakeRecorder struct {
	mu    sync.Mutex
	calls []Call
}

func (r *fakeRecorder) Record(_ context.Context, call Call) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.calls = append(r.calls, call)
}

func (r *fakeRecorder) only(t *testing.T) Call {
	t.Helper()

	r.mu.Lock()
	defer r.mu.Unlock()

	require.Len(t, r.calls, 1)

	return r.calls[0]
}

func TestRecorderGetsTheRedactedCall(t *testing.T) {
	var out lockedBuffer

	rec := &fakeRecorder{}
	tr := newTestTransport(cannedResponse(201, "application/json", `{"id":"B-42","email":"jean@example.com"}`), WithRecorder(rec))

	doRequest(t, tr, &out, http.MethodPost, "https://api.example.test/v1/bookings?api_key=k1", "application/json",
		`{"password":"hunter2","ref":"R-1"}`)

	call := rec.only(t)
	assert.Equal(t, "demo", call.APIName)
	assert.Equal(t, "11111111-2222-4333-8444-555555555555", call.RequestID)
	assert.Equal(t, time.Date(2026, 4, 21, 8, 0, 0, 125_000_000, time.UTC), call.Start)
	assert.Equal(t, 125*time.Millisecond, call.Duration)
	assert.Equal(t, http.MethodPost, call.Method)
	assert.Equal(t, "api.example.test", call.Host)
	assert.Equal(t, "/v1/bookings", call.Path)
	assert.Equal(t, "REDACTED", call.Query.Get("api_key"))
	assert.Equal(t, "REDACTED", call.RequestHeaders.Get("Authorization"))
	assert.JSONEq(t, `{"password":"REDACTED","ref":"R-1"}`, string(call.Request.Content))
	assert.Equal(t, "application/json", call.Request.ContentType)

	assert.Equal(t, 201, call.StatusCode)
	assert.Equal(t, "REDACTED", call.ResponseHeaders.Get("Set-Cookie"))
	assert.Contains(t, string(call.Response.Content), `"id":"B-42"`)
	assert.NotContains(t, string(call.Response.Content), "jean@example.com")
	assert.Equal(t, int64(len(`{"id":"B-42","email":"jean@example.com"}`)), call.Response.Size)
	assert.False(t, call.Response.Truncated)
	assert.Empty(t, call.Err)

	assert.Len(t, out.lines(), 1, "the call is still logged")
}

func TestRecorderGetsBodiesBeyondTheEntryBudget(t *testing.T) {
	var out lockedBuffer

	rec := &fakeRecorder{}
	body := strings.Repeat("x", 50_000)
	tr := newTestTransport(cannedResponse(200, "text/plain", body), WithEntryBudget(10_000), WithRecorder(rec))

	doRequest(t, tr, &out, http.MethodGet, "https://api.example.test/", "", "")

	call := rec.only(t)
	assert.Equal(t, body, string(call.Response.Content))
	assert.False(t, call.Response.Truncated)

	resp := parseEntry(t, out.lines()[0])["response"].(map[string]any)
	assert.Equal(t, true, resp["bodyTruncated"], "the log entry keeps its budget")
}

func TestRecorderFlagsBodiesCutByTheCaptureLimit(t *testing.T) {
	var out lockedBuffer

	rec := &fakeRecorder{}
	tr := newTestTransport(cannedResponse(200, "text/plain", strings.Repeat("x", 100)), WithMaxCapture(10), WithRecorder(rec))

	doRequest(t, tr, &out, http.MethodGet, "https://api.example.test/", "", "")

	call := rec.only(t)
	assert.Equal(t, strings.Repeat("x", 10), string(call.Response.Content))
	assert.Equal(t, int64(100), call.Response.Size)
	assert.True(t, call.Response.Truncated)
}

func TestRecorderMarksBinaryBodies(t *testing.T) {
	var out lockedBuffer

	rec := &fakeRecorder{}
	tr := newTestTransport(cannedResponse(200, "application/pdf", "%PDF-1.7"), WithRecorder(rec))

	doRequest(t, tr, &out, http.MethodGet, "https://api.example.test/ticket", "", "")

	call := rec.only(t)
	assert.True(t, call.Response.Binary)
	assert.Nil(t, call.Response.Content)
	assert.Equal(t, int64(len("%PDF-1.7")), call.Response.Size)
}

func TestRecorderGetsTransportErrors(t *testing.T) {
	var out lockedBuffer

	rec := &fakeRecorder{}
	boom := errors.New("dial tcp: token=abcdef1234567890xyz refused")
	tr := newTestTransport(roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, boom }), WithRecorder(rec))

	ctx := logger.CtxWithLogger(context.Background(), jsonLogger(&out))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.example.test/x", nil)
	require.NoError(t, err)

	_, err = tr.RoundTrip(req)
	require.ErrorIs(t, err, boom)

	call := rec.only(t)
	assert.Zero(t, call.StatusCode)
	assert.Nil(t, call.ResponseHeaders)
	assert.Equal(t, parseEntry(t, out.lines()[0])["error"], call.Err, "the recorded error is redacted like the logged one")
}

func TestWithoutLogEntryOnlyRecords(t *testing.T) {
	var out lockedBuffer

	rec := &fakeRecorder{}
	sink := &fakeSink{}
	tr := newTestTransport(cannedResponse(200, "application/json", `{"ok":true}`),
		WithRecorder(rec), WithoutLogEntry(), WithBodySink(sink), WithBodySinkAlways())

	doRequest(t, tr, &out, http.MethodGet, "https://api.example.test/", "", "")

	rec.only(t)
	assert.Equal(t, []string{""}, out.lines())
	assert.Empty(t, sink.puts)
}

func TestBodyKeyChoosesWhereTheSinkStoresBodies(t *testing.T) {
	var out lockedBuffer

	type tenantKey struct{}

	sink := &fakeSink{}
	tr := newTestTransport(cannedResponse(200, "application/json", `{"ok":true}`),
		WithBodySink(sink), WithBodySinkAlways(),
		WithBodyKey(func(ctx context.Context, call Call) string {
			return "tenant/" + ctx.Value(tenantKey{}).(string) + "/" + call.APIName + "/" + call.RequestID + "/"
		}))

	ctx := context.WithValue(logger.CtxWithLogger(context.Background(), jsonLogger(&out)), tenantKey{}, "acme")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.example.test/", nil)
	require.NoError(t, err)

	resp, err := tr.RoundTrip(req)
	require.NoError(t, err)
	_, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	assert.Contains(t, sink.puts, "tenant/acme/demo/11111111-2222-4333-8444-555555555555/response")
}
