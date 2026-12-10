package rcsb

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// ReadFile streams a whole RCSB file to read, which consumes the response body; the file never
// sits in memory or in the response cache, so files of any size can be hashed. A request RCSB
// turns away for a while (429, 5xx, a failed connection) is sent again, as other downloads are.
// read is called at most once: an error from it, or from reading the body, ends the call.
func (c *RemoteClient) ReadFile(ctx context.Context, pdbID string, file string, read func(io.Reader) error) (Artifact, error) {
	if read == nil {
		return Artifact{}, errors.New("RCSB file reader is nil")
	}
	artifact, err := c.GetFile(ctx, pdbID, file)
	if err != nil {
		return Artifact{}, err
	}
	body, err := c.openWithRetries(ctx, artifact.URI)
	if err != nil {
		return Artifact{}, fmt.Errorf("download RCSB file %s: %w", artifact.Filename, err)
	}
	readErr := read(body)
	closeErr := body.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return Artifact{}, fmt.Errorf("read RCSB file %s: %w", artifact.Filename, err)
	}
	return artifact, nil
}

// openWithRetries opens url as retryGet fetches it: up to getAttempts tries, waiting longer
// after each one RCSB may answer later.
func (c *RemoteClient) openWithRetries(ctx context.Context, url string) (io.ReadCloser, error) {
	for attempt := 1; ; attempt++ {
		body, err := c.openOnce(ctx, url)
		if err == nil {
			return body, nil
		}
		if !shouldRetryGet(ctx, err, attempt) {
			return nil, err
		}
		if err := waitBeforeRetry(ctx, attempt); err != nil {
			return nil, err
		}
	}
}
