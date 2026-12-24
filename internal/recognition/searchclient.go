package recognition

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"gpb/internal/config"
)

// A 512 px picture at 70 image tokens finds as well as a bigger one: the right picture in the first
// five of 800 for 93.6 % of Hungarian phrases, against 93.2 % at 1024 px and 280 tokens
// (Crossmodal-3600, measured 2026-12-24).
const (
	searchEdge  = 512
	imageTokens = 70
)

const (
	searchWidth    = 768
	queryPrefix    = "task: search result | query: "
	phraseTimeout  = 10 * time.Second
	pictureTimeout = 2 * time.Minute
)

// searchIdentity names everything a picture's vector depends on. Vectors made under different
// identities rank against each other wrongly and look right, so they are never mixed.
func searchIdentity(model string) string {
	return fmt.Sprintf("%s %dpx %d", model, searchEdge, imageTokens)
}

type searchClient struct {
	address, model, key string
	http                *http.Client
}

func newSearchClient(cfg config.Search) *searchClient {
	return &searchClient{address: cfg.BaseURL() + "/v1/embeddings", model: cfg.Model, key: cfg.APIKey,
		http: newServiceHTTPClient()}
}

type imagePart struct {
	Type     string   `json:"type"`
	ImageURL imageURL `json:"image_url"`
}

type imageURL struct {
	URL string `json:"url"`
}

type embeddingRequest struct {
	Model          string `json:"model"`
	Input          any    `json:"input"`
	EncodingFormat string `json:"encoding_format"`
	ImageTokens    int    `json:"image_tokens,omitempty"`
}

func (c *searchClient) pictures(ctx context.Context, jpegs [][]byte) ([][]int8, error) {
	input := make([][]imagePart, len(jpegs))
	for i, jpeg := range jpegs {
		address := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpeg)
		input[i] = []imagePart{{Type: "image_url", ImageURL: imageURL{URL: address}}}
	}
	request := embeddingRequest{Model: c.model, Input: input, EncodingFormat: "float", ImageTokens: imageTokens}
	return c.embed(ctx, request, len(jpegs), pictureTimeout)
}

func (c *searchClient) phrase(ctx context.Context, phrase string) ([]int8, error) {
	if strings.Contains(strings.ToLower(c.model), "embeddinggemma") {
		phrase = queryPrefix + phrase
	}
	request := embeddingRequest{Model: c.model, Input: []string{phrase}, EncodingFormat: "float"}
	vectors, err := c.embed(ctx, request, 1, phraseTimeout)
	if err != nil {
		return nil, err
	}
	return vectors[0], nil
}

func (c *searchClient) embed(ctx context.Context, request embeddingRequest, count int, timeout time.Duration) ([][]int8, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	headers := map[string]string{"Content-Type": "application/json"}
	if c.key != "" {
		headers["Authorization"] = "Bearer " + c.key
	}
	var answer struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}
	if err := post(ctx, c.http, c.address, headers, body, timeout, &answer); err != nil {
		return nil, err
	}

	if len(answer.Data) != count {
		return nil, errBadAnswer
	}
	vectors := make([][]int8, count)
	for _, entry := range answer.Data {
		if entry.Index < 0 || entry.Index >= count || vectors[entry.Index] != nil || len(entry.Embedding) != searchWidth {
			return nil, errBadAnswer
		}
		if vectors[entry.Index] = quantized(entry.Embedding); vectors[entry.Index] == nil {
			return nil, errBadAnswer
		}
	}
	return vectors, nil
}
