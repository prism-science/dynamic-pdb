package rcsb

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_should_stream_the_whole_file_without_a_range_when_reading_an_rcsb_file(t *testing.T) {
	// given
	var rangeHeader string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rangeHeader = r.Header.Get("Range")
		serveText(w, r, "/download/5AMF.cif", strings.Repeat("a", 100))
	}))
	defer server.Close()
	client := NewClient(WithBaseURLs(server.URL, server.URL, server.URL, server.URL))
	var read string

	// when
	artifact, err := client.ReadFile(context.Background(), "5amf", "5amf.cif", func(body io.Reader) error {
		contents, err := io.ReadAll(body)
		read = string(contents)
		return err
	})

	// then
	require.NoError(t, err)
	assert.Equal(t, strings.Repeat("a", 100), read)
	assert.Empty(t, rangeHeader)
	assert.Equal(t, server.URL+"/download/5AMF.cif", artifact.URI)
	assert.Nil(t, artifact.Contents)
}

func Test_should_ask_again_when_rcsb_is_busy_before_streaming_a_file(t *testing.T) {
	// given
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if requests == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		serveText(w, r, "/download/5AMF.cif", "data_5amf\n")
	}))
	defer server.Close()
	client := NewClient(WithBaseURLs(server.URL, server.URL, server.URL, server.URL))
	var read string

	// when
	_, err := client.ReadFile(context.Background(), "5amf", "5amf.cif", func(body io.Reader) error {
		contents, err := io.ReadAll(body)
		read = string(contents)
		return err
	})

	// then
	require.NoError(t, err)
	assert.Equal(t, 2, requests)
	assert.Equal(t, "data_5amf\n", read)
}

func Test_should_report_not_found_without_reading_when_rcsb_has_no_such_file(t *testing.T) {
	// given
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	client := NewClient(WithBaseURLs(server.URL, server.URL, server.URL, server.URL))
	called := false

	// when
	_, err := client.ReadFile(context.Background(), "5amf", "5amf.cif", func(io.Reader) error {
		called = true
		return nil
	})

	// then
	require.ErrorIs(t, err, ErrNotFound)
	assert.False(t, called)
}

func Test_should_return_the_readers_error_when_reading_the_body_fails(t *testing.T) {
	// given
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveText(w, r, "/download/5AMF.cif", "data_5amf\n")
	}))
	defer server.Close()
	client := NewClient(WithBaseURLs(server.URL, server.URL, server.URL, server.URL))
	readerErr := errors.New("hash failed")

	// when
	_, err := client.ReadFile(context.Background(), "5amf", "5amf.cif", func(io.Reader) error { return readerErr })

	// then
	require.ErrorIs(t, err, readerErr)
	assert.ErrorContains(t, err, "read RCSB file 5amf.cif")
}
