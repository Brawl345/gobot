package twitter

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Brawl345/gobot/plugin"
	"github.com/Brawl345/gobot/utils/tgUtils"
	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
)

type rateLimitedClient struct {
	richMessages atomic.Int32
}

func (r *rateLimitedClient) RequestWithContext(_ context.Context, _ string, method string, _ map[string]any, _ *gotgbot.RequestOpts) (json.RawMessage, error) {
	if method == "sendRichMessage" {
		r.richMessages.Add(1)
	}
	return nil, &gotgbot.TelegramError{Method: method, Code: http.StatusTooManyRequests, Description: "Too Many Requests: retry after 10"}
}

func (r *rateLimitedClient) GetAPIURL(*gotgbot.RequestOpts) string { return "" }

func (r *rateLimitedClient) FileURL(string, string, *gotgbot.RequestOpts) string { return "" }

func TestSendTweetStopsOnRateLimit(t *testing.T) {
	var downloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			downloads.Add(1)
		}
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := &rateLimitedClient{}
	b := &gotgbot.Bot{BotClient: client}
	chat := gotgbot.Chat{Id: 1, Type: "private"}
	c := plugin.GobotContext{Context: &ext.Context{
		EffectiveChat:    &chat,
		EffectiveMessage: &gotgbot.Message{MessageId: 1, Chat: chat},
	}}

	var result Result
	result.Legacy.ExtendedEntities.Media = []Medium{{Type: "photo", MediaUrlHttps: srv.URL + "/img.jpg"}}

	if err := sendTweet(b, c, result, false); !tgUtils.IsRateLimitedOrForbidden(err) {
		t.Fatalf("sendTweet returned %v, want the rate limit error", err)
	}
	if n := client.richMessages.Load(); n != 1 {
		t.Errorf("sendRichMessage called %d times, want 1", n)
	}
	if n := downloads.Load(); n != 0 {
		t.Errorf("downloaded media %d times, want 0", n)
	}
}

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
