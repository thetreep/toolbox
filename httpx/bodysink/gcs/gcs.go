// Package gcs stores HTTP bodies in a Google Cloud Storage bucket.
package gcs

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"path"

	"cloud.google.com/go/storage"

	"github.com/thetreep/toolbox/httpx/bodysink"
)

// New returns an asynchronous sink writing to gs://bucket/prefix/<key>; call Close on shutdown to flush it.
// Objects are gzip-encoded (GCS serves them decompressed to clients that do not accept gzip), typed from their
// first byte, and uploaded with a chunk just above their size: retries still work without the 16 MiB default
// buffer per upload.
func New(client *storage.Client, bucket, prefix string, opts ...bodysink.Option) bodysink.Async {
	open := func(ctx context.Context, o object) io.WriteCloser {
		w := client.Bucket(bucket).Object(o.name).NewWriter(ctx)
		w.ContentType = o.contentType
		w.ContentEncoding = "gzip"
		w.ChunkSize = o.size + 1

		return w
	}

	return newWithWriter(open, bucket, prefix, opts...)
}

type object struct {
	name        string
	contentType string
	size        int
}

type writerFunc func(ctx context.Context, o object) io.WriteCloser

func newWithWriter(open writerFunc, bucket, prefix string, opts ...bodysink.Option) bodysink.Async {
	object := func(key string) string { return path.Join(prefix, key) }
	ref := func(key string) string { return "gs://" + bucket + "/" + object(key) }

	return bodysink.New(store{open: open, object: object}, ref, opts...)
}

type store struct {
	open   writerFunc
	object func(key string) string
}

func (s store) Store(ctx context.Context, key string, body []byte) error {
	var compressed bytes.Buffer

	gz := gzip.NewWriter(&compressed)
	if _, err := gz.Write(body); err != nil {
		return err
	}

	if err := gz.Close(); err != nil {
		return err
	}

	w := s.open(ctx, object{name: s.object(key), contentType: contentType(body), size: compressed.Len()})

	if _, err := w.Write(compressed.Bytes()); err != nil {
		_ = w.Close()

		return err
	}

	return w.Close()
}

// contentType trusts the first byte: the sink only receives redacted JSON, XML or text bodies.
func contentType(body []byte) string {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return "text/plain; charset=utf-8"
	}

	switch trimmed[0] {
	case '{', '[':
		return "application/json"
	case '<':
		return "application/xml"
	default:
		return "text/plain; charset=utf-8"
	}
}
