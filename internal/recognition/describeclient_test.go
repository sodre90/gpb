package recognition

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"gpb/internal/config"
)

func TestWhatHealthSaysAboutOurModel(t *testing.T) {
	for _, test := range []struct {
		body string
		want serverState
	}{
		{`{"status":"ok","models":{"mistral-5-nano":"resident","deepseek-v4.1-flash":"parked"}}`, modelResident},
		{`{"status":"ok","models":{"mistral-5-nano":"resident","deepseek-v4.1-flash":"parked","muse":"loading"}}`, cardsWanted},
		{`{"status":"ok","models":{"mistral-5-nano":"loading"}}`, cardsWanted},
		{`{"status":"ok","models":{"mistral-5-nano":"parked","muse":"resident"}}`, cardsWanted},
		{`{"status":"ok","models":{"deepseek-v4.1-flash":"parked"},"parked":true}`, serverAsleep},
		{`{"status":"ok","models":{},"parked":true}`, serverAsleep},
		{`{"status":"ok","models":{"muse":"resident"}}`, modelUnlisted},
		{`{"status":"ok","models":{}}`, modelUnlisted},
		{`{"status":"ok"}`, serverWithoutStates},
		{`{"status":"ok","models":null}`, serverWithoutStates},
		{`{"status":"ok","models":["mistral-5-nano"]}`, serverWithoutStates},
		{`OK`, serverWithoutStates},
		{``, serverWithoutStates},
	} {
		if got := stateIn([]byte(test.body), "mistral-5-nano"); got != test.want {
			t.Errorf("%s: state %d, want %d", test.body, got, test.want)
		}
	}
}

func clientOf(address, key string) *describeClient {
	return newDescribeClient(config.Descriptions{URL: address, Model: " seeing-model ", Language: " Magyar ", APIKey: key})
}

func TestHealthIsAskedWithoutTheKey(t *testing.T) {
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/health" || r.Header.Get("Authorization") != "" {
			t.Errorf("%s %s with %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		w.WriteHeader(status)
		io.WriteString(w, residentHealth)
	}))
	t.Cleanup(server.Close)
	client := clientOf(server.URL+"/v1/", "sk-secret")

	for code, want := range map[int]serverState{
		http.StatusOK:                  modelResident,
		http.StatusNotFound:            serverWithoutStates,
		http.StatusBadGateway:          serverFailing,
		http.StatusServiceUnavailable:  serverFailing,
		http.StatusInternalServerError: serverFailing,
		http.StatusUnauthorized:        serverFailing,
		http.StatusMovedPermanently:    serverFailing,
	} {
		status = code
		if got, err := client.state(context.Background()); got != want || err != nil {
			t.Errorf("HTTP %d: state %d, %v", code, got, err)
		}
	}
}

func TestAServerThatCannotBeReachedIsNotNamed(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	client := clientOf(server.URL, "")

	state, err := client.state(context.Background())
	if state != serverUnreachable || !errors.Is(err, errRefusedConnection) {
		t.Errorf("state %d, %v", state, err)
	}
	if _, err := client.describe(context.Background(), []byte("jpeg"), time.Minute); !errors.Is(err, errRefusedConnection) {
		t.Errorf("describing: %v", err)
	}
}

func TestWhatANetworkSaysIsPutInOtherWords(t *testing.T) {
	address := &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 8000}
	for _, test := range []struct{ err, want error }{
		{&net.OpError{Op: "dial", Addr: address, Err: syscall.ECONNREFUSED}, errRefusedConnection},
		{&net.OpError{Op: "read", Addr: address, Err: syscall.ECONNRESET}, errNoConnection},
		{&net.DNSError{Name: "models.example", Err: "no such host"}, errUnknownHost},
		{context.DeadlineExceeded, errNoAnswerInTime},
		{context.Canceled, context.Canceled},
		{errBadAnswer, errBadAnswer},
		{errors.New("Post http://models.example:8000: EOF"), errNoConnection},
	} {
		if got := withoutPeer(test.err); got != test.want {
			t.Errorf("%v became %v, want %v", test.err, got, test.want)
		}
	}
	var answered *serviceError
	if !errors.As(withoutPeer(&serviceError{status: 500}), &answered) {
		t.Error("a status was lost")
	}
}

func TestARequestCarriesThePictureAndTheQuestion(t *testing.T) {
	var sent map[string]any
	var key string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("asked for %s", r.URL.Path)
		}
		key = r.Header.Get("Authorization")
		sent = nil
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			t.Error(err)
		}
		io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"content":"  \"Egy strand.\"\n"}}]}`)
	}))
	t.Cleanup(server.Close)

	text, err := clientOf(server.URL, "sk-secret").describe(context.Background(), []byte("jpeg"), time.Minute)

	if text != "Egy strand." || err != nil {
		t.Errorf("answered %q, %v", text, err)
	}
	if key != "Bearer sk-secret" {
		t.Errorf("the key was sent as %q", key)
	}
	var want map[string]any
	if err := json.Unmarshal([]byte(`{"model":"seeing-model","max_tokens":600,"temperature":0.2,
		"thinking_token_budget":0,"messages":[{"role":"user","content":[
		{"type":"image_url","image_url":{"url":"data:image/jpeg;base64,anBlZw=="}},
		{"type":"text","text":"Describe this photo in two or three plain sentences: who or what is in it, what is happening and where. Say only what is certainly visible. Quote text only if it is clearly legible; if there is none, do not mention text. Do not guess names. Write in Magyar. Answer with the description only."}]}]}`), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sent, want) {
		t.Errorf("sent %v", sent)
	}

	if _, err := clientOf(server.URL, "").describe(context.Background(), []byte("jpeg"), time.Minute); err != nil || key != "" {
		t.Errorf("without a key: %q, %v", key, err)
	}
}

func TestARequestThatIsNotAnsweredSaysSoWithoutTheAddress(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)

	_, err := clientOf(server.URL, "").describe(context.Background(), []byte("jpeg"), 50*time.Millisecond)

	if !errors.Is(err, errNoAnswerInTime) {
		t.Errorf("%v", err)
	}
}

func TestOnlyQuotationMarksAroundTheWholeAreTakenOff(t *testing.T) {
	for text, want := range map[string]string{
		`"A beach."`:            `A beach.`,
		`“A beach.”`:            `A beach.`,
		`„Egy strand.”`:         `Egy strand.`,
		`«Une plage.»`:          `Une plage.`,
		`'A beach.'`:            `A beach.`,
		`A sign says "Open".`:   `A sign says "Open".`,
		`"Open" and "Closed"`:   `"Open" and "Closed"`,
		`"A beach.`:             `"A beach.`,
		`"`:                     `"`,
		`""`:                    ``,
		`It is the dogs' toys'`: `It is the dogs' toys'`,
	} {
		if got := unquoted(text); got != want {
			t.Errorf("%s became %s", text, got)
		}
	}
}

func TestWhatCanBeKeptAsADescription(t *testing.T) {
	for _, test := range []struct {
		name, text string
		want       bool
	}{
		{"nothing", "", false},
		{"two lines", "A beach.\nTwo dogs.", true},
		{"a tab", "A\tbeach.", false},
		{"a carriage return", "A beach.\r\nTwo dogs.", false},
		{"a zero byte", "A beach.\x00", false},
		{"the longest", strings.Repeat("é", longestDescription), true},
		{"too long", strings.Repeat("é", longestDescription+1), false},
	} {
		if usable(test.text) != test.want {
			t.Errorf("%s: usable %v", test.name, !test.want)
		}
	}
}
