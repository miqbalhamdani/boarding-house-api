package proofscan

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// fakeObjects serves proof bytes by key.
type fakeObjects struct {
	content map[string][]byte
	err     error
}

var _ ObjectGetter = (*fakeObjects)(nil)

func (f *fakeObjects) Get(_ context.Context, key string) (io.ReadCloser, error) {
	if f.err != nil {
		return nil, f.err
	}
	b, ok := f.content[key]
	if !ok {
		return nil, fmt.Errorf("no such key %q", key)
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func sidecar(t *testing.T, status int, body string, gotBody *[]byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/ocr" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if gotBody != nil {
			b, _ := io.ReadAll(r.Body)
			*gotBody = b
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestPaddleScanner_ScanHappyPath(t *testing.T) {
	img := []byte("fake-image-bytes")
	var got []byte
	srv := sidecar(t, http.StatusOK, `{"lines":[
		{"text":"m-BCA","confidence":0.99},
		{"text":"08/07/2026 10:12:45","confidence":0.98},
		{"text":"Rp 2.000.000,00","confidence":0.97}
	]}`, &got)

	s := NewPaddleScanner(&fakeObjects{content: map[string][]byte{"k": img}}, srv.URL)
	result, err := s.Scan(context.Background(), "k")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(got, img) {
		t.Fatalf("sidecar did not receive the object bytes verbatim")
	}
	if result.Amount == nil || *result.Amount != 2000000 {
		t.Fatalf("want amount 2000000, got %v", result.Amount)
	}
	want := time.Date(2026, 7, 8, 3, 12, 45, 0, time.UTC)
	if result.TransferDate == nil || !result.TransferDate.Equal(want) {
		t.Fatalf("want transfer date %s, got %v", want, result.TransferDate)
	}
	if result.SenderBank == nil || *result.SenderBank != "BCA" {
		t.Fatalf("want sender bank BCA, got %v", result.SenderBank)
	}
}

func TestPaddleScanner_UnreadableReceiptIsIncomplete(t *testing.T) {
	srv := sidecar(t, http.StatusOK, `{"lines":[{"text":"lorem ipsum","confidence":0.9}]}`, nil)
	s := NewPaddleScanner(&fakeObjects{content: map[string][]byte{"k": []byte("img")}}, srv.URL)

	result, err := s.Scan(context.Background(), "k")
	if !errors.Is(err, ErrIncomplete) {
		t.Fatalf("want ErrIncomplete, got %v", err)
	}
	if result != nil {
		t.Fatalf("want nil result with ErrIncomplete, got %+v", result)
	}
}

func TestPaddleScanner_SidecarErrorIsPlainError(t *testing.T) {
	srv := sidecar(t, http.StatusInternalServerError, `{"error":"ocr inference failed"}`, nil)
	s := NewPaddleScanner(&fakeObjects{content: map[string][]byte{"k": []byte("img")}}, srv.URL)

	_, err := s.Scan(context.Background(), "k")
	if err == nil || errors.Is(err, ErrIncomplete) {
		t.Fatalf("want a plain error (fails closed), got %v", err)
	}
}

func TestPaddleScanner_MissingObjectIsPlainError(t *testing.T) {
	srv := sidecar(t, http.StatusOK, `{"lines":[]}`, nil)
	s := NewPaddleScanner(&fakeObjects{content: map[string][]byte{}}, srv.URL)

	_, err := s.Scan(context.Background(), "gone")
	if err == nil || errors.Is(err, ErrIncomplete) {
		t.Fatalf("want a plain error for a missing object, got %v", err)
	}
}

func TestPaddleScanner_HonorsContextCancellation(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-block
	}))
	t.Cleanup(func() { close(block); srv.Close() })

	s := NewPaddleScanner(&fakeObjects{content: map[string][]byte{"k": []byte("img")}}, srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	_, err := s.Scan(ctx, "k")
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want context deadline error, got %v", err)
	}
}

func TestPaddleScanner_OversizedObjectRejected(t *testing.T) {
	srv := sidecar(t, http.StatusOK, `{"lines":[]}`, nil)
	big := bytes.Repeat([]byte("x"), 5*1024*1024+1)
	s := NewPaddleScanner(&fakeObjects{content: map[string][]byte{"k": big}}, srv.URL)

	_, err := s.Scan(context.Background(), "k")
	if err == nil || errors.Is(err, ErrIncomplete) {
		t.Fatalf("want a plain error for an oversized object, got %v", err)
	}
}

func TestNew_FactorySelection(t *testing.T) {
	deps := Deps{Objects: &fakeObjects{}, PaddleURL: "http://ocr:8000"}

	tests := map[string]struct {
		kind string
		deps Deps
		want string
	}{
		"noop by name":              {kind: "noop", deps: deps, want: "noop"},
		"empty defaults to noop":    {kind: "", deps: deps, want: "noop"},
		"unknown falls back":        {kind: "gemini", deps: deps, want: "noop"},
		"paddle":                    {kind: "paddle", deps: deps, want: "paddle"},
		"paddle without url":        {kind: "paddle", deps: Deps{Objects: &fakeObjects{}}, want: "noop"},
		"paddle without object get": {kind: "paddle", deps: Deps{PaddleURL: "http://ocr:8000"}, want: "noop"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if got := New(tc.kind, tc.deps).Name(); got != tc.want {
				t.Fatalf("want scanner %q, got %q", tc.want, got)
			}
		})
	}
}
