package recognition

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"time"

	"gpb/internal/config"
	"gpb/internal/store"
)

const (
	faceWidth    = 512
	minFaceScore = 0.7
	faceTimeout  = 2 * time.Minute
)

// faceClient talks to Immich's machine-learning container. It has no authentication of any kind.
type faceClient struct {
	address, model string
	http           *http.Client
}

func newFaceClient(cfg config.Faces) *faceClient {
	return &faceClient{address: cfg.BaseURL() + "/predict", model: cfg.Model, http: newServiceHTTPClient()}
}

type detection struct {
	box    store.Box
	score  float64
	vector []int8
}

func (c *faceClient) entries() ([]byte, error) {
	model := func(options map[string]any) map[string]any {
		entry := map[string]any{"modelName": c.model}
		if options != nil {
			entry["options"] = options
		}
		return entry
	}
	return json.Marshal(map[string]any{"facial-recognition": map[string]any{
		"detection":   model(map[string]any{"minScore": minFaceScore}),
		"recognition": model(nil),
	}})
}

func (c *faceClient) form(jpeg []byte) (body []byte, contentType string, err error) {
	entries, err := c.entries()
	if err != nil {
		return nil, "", err
	}
	var out bytes.Buffer
	form := multipart.NewWriter(&out)
	if err := form.WriteField("entries", string(entries)); err != nil {
		return nil, "", err
	}
	part, err := form.CreateFormFile("image", "image.jpg")
	if err != nil {
		return nil, "", err
	}
	if _, err := part.Write(jpeg); err != nil {
		return nil, "", err
	}
	if err := form.Close(); err != nil {
		return nil, "", err
	}
	return out.Bytes(), form.FormDataContentType(), nil
}

type foundFace struct {
	BoundingBox struct {
		X1, Y1, X2, Y2 float64
	} `json:"boundingBox"`
	Embedding json.RawMessage `json:"embedding"`
	Score     float64         `json:"score"`
}

// vector reads the embedding, which the service sends as a string holding a JSON array.
func (f foundFace) vector() ([]int8, error) {
	array := []byte(f.Embedding)
	var encoded string
	if json.Unmarshal(f.Embedding, &encoded) == nil {
		array = []byte(encoded)
	}
	var values []float64
	if err := json.Unmarshal(array, &values); err != nil || len(values) != faceWidth {
		return nil, errBadAnswer
	}
	vector := quantized(values)
	if vector == nil {
		return nil, errBadAnswer
	}
	return vector, nil
}

func (c *faceClient) detect(ctx context.Context, jpeg []byte) ([]detection, error) {
	body, contentType, err := c.form(jpeg)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Faces  *[]foundFace `json:"facial-recognition"`
		Width  float64      `json:"imageWidth"`
		Height float64      `json:"imageHeight"`
	}
	headers := map[string]string{"Content-Type": contentType}
	if err := post(ctx, c.http, c.address, headers, body, faceTimeout, &answer); err != nil {
		return nil, err
	}
	if answer.Faces == nil || (len(*answer.Faces) > 0 && (answer.Width <= 0 || answer.Height <= 0)) {
		return nil, errBadAnswer
	}

	var found []detection
	for _, face := range *answer.Faces {
		vector, err := face.vector()
		if err != nil {
			return nil, err
		}
		box := store.Box{
			X0: fraction(face.BoundingBox.X1, answer.Width), Y0: fraction(face.BoundingBox.Y1, answer.Height),
			X1: fraction(face.BoundingBox.X2, answer.Width), Y1: fraction(face.BoundingBox.Y2, answer.Height),
		}
		if box.X1 > box.X0 && box.Y1 > box.Y0 {
			found = append(found, detection{box: box, score: face.Score, vector: vector})
		}
	}
	return found, nil
}

func fraction(position, side float64) float64 { return min(1, max(0, position/side)) }
