package gpt

import (
	"bytes"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func testPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestFetchImagesKeepsOrderAndStopsEarly(t *testing.T) {
	img := testPNG(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/ok/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(img)
	})
	mux.HandleFunc("/fail/", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	mux.HandleFunc("/hang/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	result := func(kind, name string) BraveImageResult {
		var r BraveImageResult
		r.Properties.URL = srv.URL + "/" + kind + "/" + name
		r.Thumbnail.Src = srv.URL + "/" + kind + "/" + name + "-thumb"
		return r
	}
	results := []BraveImageResult{
		result("fail", "a"),
		result("ok", "b"),
		result("ok", "b"),
		result("ok", "c"),
		result("hang", "d"),
		result("hang", "e"),
	}

	start := time.Now()
	got := fetchImages(results, 2)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("fetchImages waited for hanging downloads: %s", elapsed)
	}

	want := []string{srv.URL + "/ok/b", srv.URL + "/ok/c"}
	if len(got) != len(want) {
		t.Fatalf("got %d candidates, want %d", len(got), len(want))
	}
	for i, c := range got {
		if c.fullURL != want[i] {
			t.Errorf("candidate %d = %s, want %s", i, c.fullURL, want[i])
		}
	}
}
