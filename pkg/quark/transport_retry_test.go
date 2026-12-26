//go:build unix

package quark

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type scriptedTransport struct {
	calls    atomic.Int32
	failures int32
	err      error
	codes    []int
}

func (s *scriptedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	n := s.calls.Add(1)
	if n <= s.failures {
		if s.err != nil {
			return nil, s.err
		}
		return nil, &net.OpError{
			Op: "dial", Net: "tcp",
			Err: &os.SyscallError{Syscall: "connect", Err: syscall.EADDRNOTAVAIL},
		}
	}
	code := http.StatusOK
	if len(s.codes) > 0 {
		code = s.codes[0]
		if len(s.codes) > 1 {
			s.codes = s.codes[1:]
		}
	}
	body := `{"status":200,"code":0,"data":{"list":[]}}`
	if code >= 400 {
		body = `{"status":403,"code":14007,"message":"data is forbidden :[parms forbid]"}`
	}
	return &http.Response{
		StatusCode: code,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

func TestValidateSessionRetriesAddressUnavailableUntilRecovery(t *testing.T) {
	transport := &scriptedTransport{failures: 3}
	c := NewClient(NewCookieStore("__kuus=k; __uus=u"), Options{DriveBaseURL: "https://drive.invalid", Transport: transport})
	var delays []int
	c.retryDelay = func(attempt int) time.Duration {
		delays = append(delays, attempt)
		return 0
	}
	if err := c.ValidateSession(context.Background()); err != nil {
		t.Fatalf("transient dial failure was not recovered: %v", err)
	}
	if transport.calls.Load() != 4 {
		t.Fatalf("got %d transport calls, want 4", transport.calls.Load())
	}
	if len(delays) != 3 || delays[0] != 0 || delays[1] != 1 || delays[2] != 2 {
		t.Fatalf("transport retry indices = %v, want [0 1 2]", delays)
	}
}

func TestValidateSessionDoesNotMaskPersistentAddressUnavailable(t *testing.T) {
	transport := &scriptedTransport{failures: maxAPITransportAttempts + 5}
	c := NewClient(NewCookieStore("__kuus=k; __uus=u"), Options{DriveBaseURL: "https://drive.invalid", Transport: transport})
	var delays int
	c.retryDelay = func(int) time.Duration { delays++; return 0 }
	err := c.ValidateSession(context.Background())
	if err == nil || !errors.Is(err, syscall.EADDRNOTAVAIL) {
		t.Fatalf("persistent transport error = %v, want wrapped EADDRNOTAVAIL", err)
	}
	if transport.calls.Load() != maxAPITransportAttempts || delays != maxAPITransportAttempts-1 {
		t.Fatalf("calls=%d delays=%d, want %d and %d", transport.calls.Load(), delays, maxAPITransportAttempts, maxAPITransportAttempts-1)
	}
}

func TestValidateSessionOnlyBrieflyRetriesNonTransientTransportError(t *testing.T) {
	transport := &scriptedTransport{failures: 10, err: errors.New("synthetic certificate failure")}
	c := NewClient(NewCookieStore("__kuus=k; __uus=u"), Options{DriveBaseURL: "https://drive.invalid", Transport: transport})
	c.retryDelay = func(int) time.Duration { return 0 }
	err := c.ValidateSession(context.Background())
	if err == nil || !strings.Contains(err.Error(), "synthetic certificate failure") {
		t.Fatalf("error = %v", err)
	}
	if transport.calls.Load() != maxAPIAttempts {
		t.Fatalf("got %d transport calls, want %d", transport.calls.Load(), maxAPIAttempts)
	}
}

func TestValidateSessionDoesNotRetryForbiddenApplicationCode(t *testing.T) {
	transport := &scriptedTransport{codes: []int{http.StatusForbidden}}
	c := NewClient(NewCookieStore("__kuus=k; __uus=u"), Options{DriveBaseURL: "https://drive.invalid", Transport: transport})
	c.retryDelay = func(int) time.Duration { t.Fatal("application rejection must not enter transport backoff"); return 0 }
	err := c.ValidateSession(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != 14007 || apiErr.HTTPStatus != http.StatusForbidden {
		t.Fatalf("error = %#v, want APIError 403/14007", err)
	}
	if transport.calls.Load() != 1 {
		t.Fatalf("got %d transport calls, want 1", transport.calls.Load())
	}
}
