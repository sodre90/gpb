package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"

	"golang.org/x/time/rate"

	"gpb/internal/auth"
	"gpb/internal/gphotos"
	"gpb/internal/pictures"
)

// GridBurst lets a freshly opened grid page fill visibly faster than the steady rate, then
// settle back to it. The steady rate is what Google sees over a minute of scrolling.
const GridBurst = 16

// imageTurns is how many requests may hold a reservation at the bucket at once.
const imageTurns = 4

// ImageSource hands out Google's images through a gphotos client built from whatever session the
// auth manager currently holds, rebuilding it when a warmup replaces the session. It exists
// because the grid and the sweep need Google as they go, while the sync engine builds its client
// per run. Each user of one makes its own, with its own pace.
type ImageSource struct {
	auth  *auth.Manager
	queue *imageQueue

	mu      sync.Mutex
	session *auth.Session
	cached  *gphotos.Client
}

func NewImageSource(manager *auth.Manager, requestsPerSecond float64, burst int) *ImageSource {
	return &ImageSource{
		auth:  manager,
		queue: newImageQueue(requestsPerSecond, burst),
	}
}

// imageQueue paces image requests, letting only a few of them hold a turn at the token bucket at
// once. A rate.Limiter hands every arrival a reservation on the spot, and a cancelled reservation
// gives its turn back only when nobody arrived after it — so a screen of images the browser let go
// of (a jump along the timeline's rail) would leave its seconds of turns spent, and the next
// screen's pictures would wait behind ghosts. Eighty cancelled waits cost a fresh request 7.7 s in
// a local experiment. A request waiting here holds no reservation, so its cancellation costs
// nothing, and a handful of turns is enough to keep the bucket drained: a turn is held only for
// the wait, never for the fetch.
type imageQueue struct {
	limiter *rate.Limiter
	turns   chan struct{}
}

func newImageQueue(requestsPerSecond float64, burst int) *imageQueue {
	return &imageQueue{
		limiter: rate.NewLimiter(rate.Limit(requestsPerSecond), burst),
		turns:   make(chan struct{}, imageTurns),
	}
}

func (q *imageQueue) Wait(ctx context.Context) error {
	select {
	case q.turns <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-q.turns }()
	return q.limiter.Wait(ctx)
}

// clientForSession returns a client built from the session the manager holds right now.
// Images deliberately never trigger a warmup: a warmup takes a browser and a minute, and
// a grid page that quietly launched Chromium because someone scrolled would be a surprising
// thing for this app to do.
func (s *ImageSource) clientForSession() (*gphotos.Client, error) {
	session, ok := s.auth.Session()
	if !ok {
		return nil, auth.ErrAuthRequired
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.cached != nil && s.session == session {
		return s.cached, nil
	}

	client, err := gphotos.NewClient(session)
	if err != nil {
		return nil, err
	}
	// Its own bucket, not the sync engine's: throttling a grid somebody is scrolling to the
	// nightly backup's pace would make it unusable.
	client.Throttle(s.queue)

	s.session, s.cached = session, client
	return client, nil
}

// Thumbnail is the grid's image, and what thumbs.Fetcher asks for.
func (s *ImageSource) Thumbnail(ctx context.Context, baseURL string, w io.Writer) (int64, error) {
	client, err := s.clientForSession()
	if err != nil {
		return 0, err
	}
	return client.Thumbnail(ctx, baseURL, w)
}

// Rendition is a picture for search and faces to look at. Its errors are in the words
// pictures.Renditions promises.
func (s *ImageSource) Rendition(ctx context.Context, baseURL string, edge int, w io.Writer) (int64, error) {
	client, err := s.clientForSession()
	if err != nil {
		return 0, fmt.Errorf("%w: %w", pictures.ErrNotNow, err)
	}
	written, err := client.Rendition(ctx, baseURL, edge, w)
	return written, asRenditionError(err)
}

func asRenditionError(err error) error {
	var httpErr *gphotos.HTTPError
	status := 0
	if errors.As(err, &httpErr) {
		status = httpErr.StatusCode
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, gphotos.ErrNoThumbnail), status == http.StatusNotFound:
		return fmt.Errorf("%w: %w", pictures.ErrUnreadable, err)
	case errors.Is(err, gphotos.ErrSessionRejected), status == http.StatusTooManyRequests:
		return fmt.Errorf("%w: %w", pictures.ErrNotNow, err)
	default:
		return err
	}
}
