package gcs

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type memWriter struct {
	bytes.Buffer
	object  object
	closeFn func(o object, body []byte)
	failOn  error
}

func (w *memWriter) Write(p []byte) (int, error) {
	if w.failOn != nil {
		return 0, w.failOn
	}

	return w.Buffer.Write(p)
}

func (w *memWriter) Close() error {
	w.closeFn(w.object, w.Bytes())

	return nil
}

type stored struct {
	object object
	body   string
}

func memBucket() (writerFunc, func() map[string]stored) {
	var (
		mu      sync.Mutex
		objects = map[string]stored{}
	)

	open := func(_ context.Context, o object) io.WriteCloser {
		return &memWriter{object: o, closeFn: func(o object, body []byte) {
			mu.Lock()
			defer mu.Unlock()

			objects[o.name] = stored{object: o, body: string(body)}
		}}
	}

	return open, func() map[string]stored {
		mu.Lock()
		defer mu.Unlock()

		return objects
	}
}

func gunzip(t *testing.T, body string) string {
	t.Helper()

	r, err := gzip.NewReader(bytes.NewReader([]byte(body)))
	require.NoError(t, err)

	out, err := io.ReadAll(r)
	require.NoError(t, err)

	return string(out)
}

func TestKeyAndRefLayout(t *testing.T) {
	open, objects := memBucket()
	sink := newWithWriter(open, "bucket", "outgoing-http")

	key := "2026-04-21/example-api/11111111-2222-4333-8444-555555555555/response"
	ref, err := sink.Put(context.Background(), key, []byte(`{"redacted":true}`))
	require.NoError(t, err)
	require.NoError(t, sink.Close(context.Background()))

	assert.Equal(t, "gs://bucket/outgoing-http/"+key, ref)
	require.Contains(t, objects(), "outgoing-http/"+key)
	assert.JSONEq(t, `{"redacted":true}`, gunzip(t, objects()["outgoing-http/"+key].body))
}

func TestObjectsAreGzippedAndTyped(t *testing.T) {
	open, objects := memBucket()
	sink := newWithWriter(open, "bucket", "")

	bodies := map[string]string{
		"json": "  {\"a\":1}",
		"list": `[1,2]`,
		"xml":  `<?xml version="1.0"?><a/>`,
		"text": `plain`,
	}
	for key, body := range bodies {
		_, err := sink.Put(context.Background(), key, []byte(body))
		require.NoError(t, err)
	}

	require.NoError(t, sink.Close(context.Background()))

	want := map[string]string{
		"json": "application/json",
		"list": "application/json",
		"xml":  "application/xml",
		"text": "text/plain; charset=utf-8",
	}
	for key, contentType := range want {
		got := objects()[key]
		assert.Equal(t, contentType, got.object.contentType, key)
		assert.Equal(t, len(got.body), got.object.size, key)
		assert.Equal(t, bodies[key], gunzip(t, got.body), key)
	}
}

func TestWriteErrorIsReturnedByStore(t *testing.T) {
	boom := errors.New("boom")
	open := func(_ context.Context, o object) io.WriteCloser {
		return &memWriter{object: o, failOn: boom, closeFn: func(object, []byte) {}}
	}

	err := store{open: open, object: func(k string) string { return k }}.Store(context.Background(), "k", []byte("x"))
	assert.ErrorIs(t, err, boom)
}
