// Package reqbody reads a request body that the client may have compressed.
//
// The page holds the report and posts it back to the server, once per step of
// a hosted scan and once for every rendered download. A report is JSON with a
// great deal of repetition, so the page gzips it: measured on a real report,
// 856 KB went to 212 KB. That matters on a hosted deployment, where the
// platform refuses a request body over a few megabytes whatever the function
// would have accepted.
package reqbody

import (
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// ErrTooLarge is returned by a read that would hand the caller more than the
// size it asked to be held to.
var ErrTooLarge = errors.New("the request body is larger than this server accepts")

// Open returns the request body, inflated if it is gzipped.
//
// There are two limits because compression makes them different things. wire
// bounds what is read off the connection. size bounds what the caller is
// handed, and it is the one that protects memory: a few kilobytes of gzip can
// inflate to gigabytes, so a limit on the wire alone bounds nothing.
//
// Whether the body is gzipped is decided by looking at it, not by trusting
// Content-Encoding. A proxy in front of the server may inflate a body and
// leave the header, or strip the header and leave the body, and either
// mistake would otherwise turn every request into a parse error. A gzip
// stream starts with two bytes that no JSON document can start with.
func Open(w http.ResponseWriter, r *http.Request, wire, size int64) (io.ReadCloser, error) {
	br := bufio.NewReader(http.MaxBytesReader(w, r.Body, wire))
	// A Peek that fails (an empty body, or one byte) is not an error here:
	// the caller's first Read reports whatever is wrong with the body.
	if magic, err := br.Peek(2); err == nil && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err := gzip.NewReader(br)
		if err != nil {
			return nil, fmt.Errorf("the compressed request body could not be opened: %w", err)
		}
		return &capped{r: gz, left: size, close: gz.Close}, nil
	}
	return &capped{r: br, left: size}, nil
}

// TooLarge reports whether err means the body was over either limit, so a
// handler can answer 413 with something more useful than a parse error.
func TooLarge(err error) bool {
	var wire *http.MaxBytesError
	return errors.Is(err, ErrTooLarge) || errors.As(err, &wire)
}

// capped hands out at most left bytes and then fails, rather than ending
// quietly: a body cut short at the limit would parse as a truncated document
// and be reported as malformed, which sends the reader looking for the wrong
// problem.
type capped struct {
	r     io.Reader
	left  int64
	close func() error
}

func (c *capped) Read(p []byte) (int, error) {
	if c.left <= 0 {
		var one [1]byte
		n, err := c.r.Read(one[:])
		if n > 0 {
			return 0, ErrTooLarge
		}
		return 0, err
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	return n, err
}

func (c *capped) Close() error {
	if c.close != nil {
		return c.close()
	}
	return nil
}
