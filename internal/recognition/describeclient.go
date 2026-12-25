package recognition

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"gpb/internal/config"
)

const (
	descriptionEdge        = 640
	descriptionTokens      = 600
	descriptionTemperature = 0.2
	longestDescription     = 2000

	healthTimeout   = 10 * time.Second
	maxHealthAnswer = 1 << 20
)

const describeThis = "Describe this photo in two or three plain sentences: who or what is in it, what is happening and " +
	"where. Say only what is certainly visible. Quote text only if it is clearly legible; if there is none, " +
	"do not mention text. Do not guess names. Write in %s. Answer with the description only."

var (
	errNoAnswerInTime    = errors.New("it did not answer in time")
	errUnknownHost       = errors.New("its name could not be looked up")
	errRefusedConnection = errors.New("the connection was refused")
	errNoConnection      = errors.New("the connection failed")
)

// describeClient talks to a server with the chat completions protocol whose model can see pictures.
type describeClient struct {
	chatAddress, healthAddress string
	model, key, language       string
	http                       *http.Client
}

func newDescribeClient(cfg config.Descriptions) *describeClient {
	return &describeClient{
		chatAddress:   cfg.BaseURL() + "/v1/chat/completions",
		healthAddress: cfg.BaseURL() + "/health",
		model:         strings.TrimSpace(cfg.Model),
		key:           cfg.APIKey,
		language:      strings.TrimSpace(cfg.Language),
		http:          newServiceHTTPClient(),
	}
}

type contentPart struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *imageURL `json:"image_url,omitempty"`
}

type chatMessage struct {
	Role    string        `json:"role"`
	Content []contentPart `json:"content"`
}

type chatRequest struct {
	Model       string  `json:"model"`
	MaxTokens   int     `json:"max_tokens"`
	Temperature float64 `json:"temperature"`
	// Zero keeps a reasoning model from thinking its way past max_tokens.
	ThinkingTokenBudget int           `json:"thinking_token_budget"`
	Messages            []chatMessage `json:"messages"`
}

func (c *describeClient) request(jpeg []byte) chatRequest {
	picture := imageURL{URL: "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpeg)}
	return chatRequest{Model: c.model, MaxTokens: descriptionTokens, Temperature: descriptionTemperature,
		Messages: []chatMessage{{Role: "user", Content: []contentPart{
			{Type: "image_url", ImageURL: &picture},
			{Type: "text", Text: fmt.Sprintf(describeThis, c.language)},
		}}}}
}

// describe asks about one picture. An answer that is not a whole and plain description is
// errBadAnswer. Its errors name neither the address nor anything the server said.
func (c *describeClient) describe(ctx context.Context, jpeg []byte, timeout time.Duration) (string, error) {
	body, err := json.Marshal(c.request(jpeg))
	if err != nil {
		return "", err
	}
	headers := map[string]string{"Content-Type": "application/json"}
	if c.key != "" {
		headers["Authorization"] = "Bearer " + c.key
	}
	var answer struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := post(ctx, c.http, c.chatAddress, headers, body, timeout, &answer); err != nil {
		return "", withoutPeer(err)
	}
	if len(answer.Choices) == 0 || answer.Choices[0].FinishReason != "stop" {
		return "", errBadAnswer
	}
	text := unquoted(strings.TrimSpace(answer.Choices[0].Message.Content))
	if !usable(text) {
		return "", errBadAnswer
	}
	return text, nil
}

var quotationMarks = []struct{ opening, closing string }{
	{`"`, `"`}, {`'`, `'`}, {"“", "”"}, {"„", "”"}, {"„", "“"}, {"‘", "’"}, {"«", "»"},
}

// unquoted takes off a pair of quotation marks that stands around the whole of the text. With more
// of the same marks inside, the outer two may belong to two quotations, and they stay.
func unquoted(text string) string {
	for _, pair := range quotationMarks {
		inner, opens := strings.CutPrefix(text, pair.opening)
		inner, closes := strings.CutSuffix(inner, pair.closing)
		if opens && closes && !strings.Contains(inner, pair.opening) && !strings.Contains(inner, pair.closing) {
			return strings.TrimSpace(inner)
		}
	}
	return text
}

func usable(description string) bool {
	return description != "" && utf8.RuneCountInString(description) <= longestDescription &&
		!strings.ContainsFunc(description, func(r rune) bool { return r != '\n' && unicode.IsControl(r) })
}

// state looks at /health, which takes no key, never wakes the server and does not count as use. A
// key is left off on purpose: a request that carries it wakes the server.
func (c *describeClient) state(ctx context.Context) (serverState, error) {
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.healthAddress, nil)
	if err != nil {
		return serverUnreachable, errNoConnection
	}
	response, err := c.http.Do(request)
	if err != nil {
		return serverUnreachable, withoutPeer(withoutAddress(err))
	}
	defer response.Body.Close()

	body, err := io.ReadAll(io.LimitReader(response.Body, maxHealthAnswer))
	switch {
	case response.StatusCode == http.StatusNotFound:
		return serverWithoutStates, nil
	case response.StatusCode != http.StatusOK:
		return serverFailing, nil
	case err != nil:
		return serverUnreachable, errNoConnection
	default:
		return stateIn(body, c.model), nil
	}
}

// stateIn reads what /health said. A server that says nothing about models is another kind.
func stateIn(body []byte, model string) serverState {
	var said struct {
		Models map[string]any `json:"models"`
		Parked any            `json:"parked"`
	}
	if json.Unmarshal(body, &said) != nil || said.Models == nil {
		return serverWithoutStates
	}
	// A server that sleeps does not list every model, so this is asked before whether ours is there.
	if said.Parked == true {
		return serverAsleep
	}
	state, listed := said.Models[model]
	switch {
	case !listed:
		return modelUnlisted
	case state != "resident" || slices.Contains(slices.Collect(maps.Values(said.Models)), any("loading")):
		return cardsWanted
	default:
		return modelResident
	}
}

// withoutPeer puts a failed connection in words of gpb's own: what the network says names the host
// and the port.
func withoutPeer(err error) error {
	var answered *serviceError
	var lookup *net.DNSError
	switch {
	case errors.As(err, &answered), errors.Is(err, errBadAnswer), errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, context.DeadlineExceeded):
		return errNoAnswerInTime
	case errors.As(err, &lookup):
		return errUnknownHost
	case errors.Is(err, syscall.ECONNREFUSED):
		return errRefusedConnection
	default:
		return errNoConnection
	}
}
