package uploadcoord

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"

	"gopds-api/internal/uploadproto"
)

// ParserClient runs one job on the sandboxed parser.
type ParserClient interface {
	Do(ctx context.Context, h *uploadproto.RequestHeader, input []byte, caps uploadproto.ReplyCaps) (uploadproto.Reply, error)
}

// StatusError is a parser answer other than 200: busy, unhealthy, a job
// deadline, a refused request.
type StatusError struct{ Code int }

func (e *StatusError) Error() string { return fmt.Sprintf("upload parser answered %d", e.Code) }

const (
	// refusedConnectWindow is how long after start a refused connect is
	// retried. k3s's kube-router rejects a new pod's connections until it
	// adds the pod to the parser's NetworkPolicy, seen for several seconds
	// and passing within 30 s in the phase 1 cluster proof.
	refusedConnectWindow = 90 * time.Second
	refusedConnectRetry  = time.Second
	parserDialTimeout    = 10 * time.Second
	// statusBodyLimit bounds what is read of a non-200 answer.
	statusBodyLimit = 4 << 10
)

type httpParserClient struct {
	url     string
	timeout time.Duration
	// started is when the client was made; refused connects are retried
	// until refusedWindow after it, every retryEvery.
	started       time.Time
	refusedWindow time.Duration
	retryEvery    time.Duration
	dial          func(ctx context.Context, network, addr string) (net.Conn, error)
}

// NewHTTPParserClient is the parser at baseURL; each job, reading its reply
// included, is bounded by timeout. A refused connect in the first 90 seconds
// after it was made is retried without counting: no request reached the
// parser, so no job runs twice. Nothing else is retried here.
func NewHTTPParserClient(baseURL string, timeout time.Duration) ParserClient {
	return newHTTPParserClient(baseURL, timeout)
}

func newHTTPParserClient(baseURL string, timeout time.Duration) *httpParserClient {
	dialer := &net.Dialer{Timeout: parserDialTimeout}
	return &httpParserClient{url: strings.TrimRight(baseURL, "/") + "/v1/job", timeout: timeout, started: time.Now(),
		refusedWindow: refusedConnectWindow, retryEvery: refusedConnectRetry, dial: dialer.DialContext}
}

// dialError marks a failure to connect: nothing of the request was sent.
type dialError struct{ err error }

func (e *dialError) Error() string { return "connecting to the upload parser: " + e.err.Error() }
func (e *dialError) Unwrap() error { return e.err }

// refusedConnect reports a connection the parser's address refused before
// any request byte was written.
func refusedConnect(err error) bool {
	var d *dialError
	return errors.As(err, &d) && errors.Is(d.err, syscall.ECONNREFUSED)
}

// Do sends one job and reads its reply under caps.
func (c *httpParserClient) Do(ctx context.Context, h *uploadproto.RequestHeader, input []byte,
	caps uploadproto.ReplyCaps) (uploadproto.Reply, error) {
	var frame bytes.Buffer
	if err := uploadproto.WriteRequest(&frame, h, input); err != nil {
		return uploadproto.Reply{}, err
	}
	for {
		reply, err := c.once(ctx, frame.Bytes(), caps)
		if err == nil || !refusedConnect(err) || time.Since(c.started) >= c.refusedWindow {
			return reply, err
		}
		select {
		case <-ctx.Done():
			return uploadproto.Reply{}, ctx.Err()
		case <-time.After(c.retryEvery):
		}
	}
}

func (c *httpParserClient) once(ctx context.Context, frame []byte, caps uploadproto.ReplyCaps) (uploadproto.Reply, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(frame))
	if err != nil {
		return uploadproto.Reply{}, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	client := &http.Client{
		// A redirect would send the job again after the parser read it: the
		// redirect's own status is the answer.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			// One connection per job: a job is long and rare, and a pooled
			// connection would outlive a policy change on the way.
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				conn, dialErr := c.dial(ctx, network, addr)
				if dialErr != nil {
					return nil, &dialError{err: dialErr}
				}
				return conn, nil
			},
		}}
	resp, err := client.Do(req)
	if err != nil {
		return uploadproto.Reply{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.CopyN(io.Discard, resp.Body, statusBodyLimit)
		return uploadproto.Reply{}, &StatusError{Code: resp.StatusCode}
	}
	return uploadproto.ReadReply(resp.Body, caps)
}
