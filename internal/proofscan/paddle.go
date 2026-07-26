package proofscan

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/iqbal-hamdani/go-backend/internal/storage"
)

// ObjectGetter is the single storage capability a scan needs: fetch the proof
// image bytes. Declared here (consumer side) so the storage.Store interface
// and its test fakes stay untouched.
type ObjectGetter interface {
	Get(ctx context.Context, key string) (io.ReadCloser, error)
}

// PaddleScanner extracts receipt fields by sending the proof image to the
// PaddleOCR sidecar (ocr-service/) and parsing the recognized text lines. The
// sidecar is a dumb OCR box; every bit of receipt knowledge lives in
// parseReceipt so it is unit-testable without a model.
type PaddleScanner struct {
	objects ObjectGetter
	baseURL string
	// client carries no Timeout of its own: the worker wraps every Scan in a
	// 60s context, which bounds the whole fetch-and-parse round trip.
	client *http.Client
}

// NewPaddleScanner constructs a PaddleScanner talking to the sidecar at baseURL.
func NewPaddleScanner(objects ObjectGetter, baseURL string) *PaddleScanner {
	return &PaddleScanner{objects: objects, baseURL: baseURL, client: &http.Client{}}
}

// Name implements Scanner.
func (s *PaddleScanner) Name() string { return ScannerPaddle }

// ocrResponse is the sidecar's POST /ocr payload.
type ocrResponse struct {
	Lines []ocrLine `json:"lines"`
}

// Scan implements Scanner. Any transport or sidecar failure is returned as a
// plain error — the worker records it and fails closed to manual review.
func (s *PaddleScanner) Scan(ctx context.Context, objectKey string) (*Result, error) {
	rc, err := s.objects.Get(ctx, objectKey)
	if err != nil {
		return nil, fmt.Errorf("fetch proof object: %w", err)
	}
	defer rc.Close()

	// The presign policy caps uploads at MaxProofFileSize; anything larger
	// here means the key does not point at a proof upload.
	img, err := io.ReadAll(io.LimitReader(rc, storage.MaxProofFileSize+1))
	if err != nil {
		return nil, fmt.Errorf("read proof object: %w", err)
	}
	if len(img) > storage.MaxProofFileSize {
		return nil, fmt.Errorf("proof object exceeds %d bytes", storage.MaxProofFileSize)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.baseURL+"/ocr", bytes.NewReader(img))
	if err != nil {
		return nil, fmt.Errorf("build ocr request: %w", err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call ocr sidecar: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("ocr sidecar returned %d: %s", resp.StatusCode, bytes.TrimSpace(body))
	}

	var out ocrResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode ocr response: %w", err)
	}

	result := parseReceipt(out.Lines)
	// The two fields every receipt must yield (see ErrIncomplete): without
	// them DeriveProofVerdict has nothing to evaluate, and the worker
	// discards partial results on error anyway.
	if result.Amount == nil || result.TransferDate == nil {
		return nil, ErrIncomplete
	}
	return result, nil
}
