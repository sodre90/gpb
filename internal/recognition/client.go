package recognition

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// maxAnswer bounds what a service may send back: four vectors, or the faces of one picture.
const maxAnswer = 16 << 20

type serviceError struct{ status int }

func (e *serviceError) Error() string { return fmt.Sprintf("it answered HTTP %d", e.status) }

var errBadAnswer = errors.New("it sent an answer gpb cannot use")

// verdict is what a failed request says about where the fault lies.
type verdict int

const (
	// faultUnclear is a failure that a broken service and one impossible picture both produce.
	faultUnclear verdict = iota
	requestRefused
	serviceAtFault
)

func judge(err error) verdict {
	var answered *serviceError
	if !errors.As(err, &answered) {
		return faultUnclear
	}
	// Only these two say anything about the picture. A picture marked unreadable for any other
	// answer would be marked for something that is wrong elsewhere.
	switch answered.status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return requestRefused
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
		http.StatusMethodNotAllowed, http.StatusTooManyRequests:
		return serviceAtFault
	default:
		return faultUnclear
	}
}

// newServiceHTTPClient follows no redirect: photographs go to the address that was configured and
// to no other that an answer from it names.
func newServiceHTTPClient() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// post sends one request and decodes the answer. Its errors carry neither the address asked nor
// anything the service said, since either may hold what was sent.
func post(ctx context.Context, client *http.Client, address string, headers map[string]string, body []byte,
	timeout time.Duration, into any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return errors.New("its address cannot be used")
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}

	response, err := client.Do(request)
	if err != nil {
		return withoutAddress(err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(response.Body, maxAnswer))
		return &serviceError{status: response.StatusCode}
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, maxAnswer)).Decode(into); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errBadAnswer
	}
	return nil
}

func withoutAddress(err error) error {
	var requestErr *url.Error
	if errors.As(err, &requestErr) {
		return requestErr.Err
	}
	return err
}
