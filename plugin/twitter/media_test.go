package twitter

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMeasureVariantsStopsAtFirstURLSizedVariant(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, ":orig"):
			w.Header().Set("Content-Length", "20000000")
		case r.URL.Query().Get("name") == "4096x4096":
			w.Header().Set("Content-Length", "1000")
		default:
			<-r.Context().Done()
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	p := &preparedMedium{medium: Medium{Type: "photo", MediaUrlHttps: srv.URL + "/img.jpg"}}

	start := time.Now()
	p.measureVariants()
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("measureVariants waited for an unneeded variant: %s", elapsed)
	}

	want := []int64{20_000_000, 1000, sizeUnknown}
	for i, v := range p.variants {
		if v.size != want[i] {
			t.Errorf("variant %d size = %d, want %d", i, v.size, want[i])
		}
	}

	if !p.choose(maxFileUploadSize) || p.size != 1000 || p.fullSize != 20_000_000 {
		t.Errorf("choose picked size %d (full %d)", p.size, p.fullSize)
	}
}
