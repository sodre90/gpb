package engine

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"gpb/internal/auth"
	"gpb/internal/config"
	"gpb/internal/gphotos"
	"gpb/internal/pictures"
)

// A jump along the timeline's rail lets go of a screen of thumbnails at once. The pictures
// asked for next must not wait behind them: a cancelled request has to give its turn back.
func TestCancelledImageRequestsGiveTheirTurnBack(t *testing.T) {
	queue := newImageQueue(8, GridBurst)

	abandoned, letGo := context.WithCancel(t.Context())
	var waiting sync.WaitGroup
	for range 80 {
		waiting.Add(1)
		go func() {
			defer waiting.Done()
			queue.Wait(abandoned)
		}()
	}
	time.Sleep(50 * time.Millisecond)
	letGo()
	waiting.Wait()

	start := time.Now()
	if err := queue.Wait(t.Context()); err != nil {
		t.Fatalf("a fresh request failed: %v", err)
	}
	// Eighty abandoned waits on a bare rate.Limiter left the next request 7.7 s of ghosts to
	// wait behind; with turns held only by the few at the bucket, it is under a second.
	if took := time.Since(start); took > time.Second {
		t.Errorf("a fresh request waited %v behind eighty cancelled ones", took.Round(time.Millisecond))
	}
}

// The bucket's burst still lets a fresh page fill at once: sixteen requests at a time pass
// without pacing, in whatever order the few turns admit them.
func TestAFreshPageStillGetsItsBurst(t *testing.T) {
	queue := newImageQueue(8, GridBurst)

	start := time.Now()
	var waiting sync.WaitGroup
	for range GridBurst {
		waiting.Add(1)
		go func() {
			defer waiting.Done()
			queue.Wait(t.Context())
		}()
	}
	waiting.Wait()
	if took := time.Since(start); took > 200*time.Millisecond {
		t.Errorf("a burst of %d took %v, want it at once", GridBurst, took.Round(time.Millisecond))
	}
}

func TestWithNobodySignedInAPictureIsNotToBeHadJustNow(t *testing.T) {
	source := NewImageSource(auth.NewManager(t.TempDir(), config.Defaults().Browser), 1, 1)

	_, err := source.Rendition(t.Context(), "https://photos.fife.usercontent.google.com/pw/x", 1440, &bytes.Buffer{})

	if !errors.Is(err, pictures.ErrNotNow) || errors.Is(err, pictures.ErrUnreadable) {
		t.Errorf("got %v", err)
	}
}

func TestOnlyAMissingPictureIsUnreadable(t *testing.T) {
	for name, expectation := range map[string]struct {
		err                error
		unreadable, notNow bool
	}{
		"gone":            {err: &gphotos.HTTPError{StatusCode: http.StatusNotFound}, unreadable: true},
		"no address":      {err: gphotos.ErrNoThumbnail, unreadable: true},
		"signed out":      {err: gphotos.ErrSessionRejected, notNow: true},
		"too many":        {err: &gphotos.HTTPError{StatusCode: http.StatusTooManyRequests}, notNow: true},
		"google is down":  {err: &gphotos.HTTPError{StatusCode: http.StatusBadGateway}},
		"network failure": {err: errors.New("connection refused")},
		"unknown host":    {err: gphotos.ErrUnknownContentHost},
	} {
		got := asRenditionError(expectation.err)
		if !errors.Is(got, expectation.err) {
			t.Errorf("%s: %v lost its cause", name, got)
		}
		if errors.Is(got, pictures.ErrUnreadable) != expectation.unreadable || errors.Is(got, pictures.ErrNotNow) != expectation.notNow {
			t.Errorf("%s: %v", name, got)
		}
	}
}
