package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// stubMedia points every service endpoint at one stub server whose
// handler is keyed by path, and returns a restore function.
func stubMedia(t *testing.T, h http.Handler) func() {
	t.Helper()
	srv := httptest.NewServer(h)
	old := map[string]*string{
		"title": &mediaNetflixTitleURL, "home": &mediaNetflixHomeURL, "disney": &mediaDisneyURL,
		"yt": &mediaYouTubeURL, "tt": &mediaTikTokURL, "api": &mediaOpenAIURL, "trace": &mediaChatGPTTraceURL,
	}
	saved := map[string]string{}
	for k, p := range old {
		saved[k] = *p
	}
	mediaNetflixTitleURL = srv.URL + "/title"
	mediaNetflixHomeURL = srv.URL + "/home"
	mediaDisneyURL = srv.URL + "/disney"
	mediaYouTubeURL = srv.URL + "/premium"
	mediaTikTokURL = srv.URL + "/tiktok"
	mediaOpenAIURL = srv.URL + "/api"
	mediaChatGPTTraceURL = srv.URL + "/trace"
	return func() {
		srv.Close()
		for k, p := range old {
			*p = saved[k]
		}
	}
}

func TestMediaCheckNetflixVerdicts(t *testing.T) {
	mux := http.NewServeMux()
	mode := "full"
	mux.HandleFunc("/title", func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "full":
			w.Write([]byte(`{"countryCode":"US"}`))
		case "partial", "blocked":
			w.WriteHeader(404)
		}
	})
	mux.HandleFunc("/home", func(w http.ResponseWriter, r *http.Request) {
		if mode == "blocked" {
			w.WriteHeader(403)
			return
		}
		w.Write([]byte(`{"countryCode":"JP"}`))
	})
	defer stubMedia(t, mux)()
	ctx := context.Background()
	client := mediaClient("tcp4", true)

	if got := mediaCheckNetflix(ctx, client); got.Status != model.MediaStatusFull || got.Region != "US" {
		t.Fatal("full", got)
	}
	mode = "partial"
	if got := mediaCheckNetflix(ctx, client); got.Status != model.MediaStatusPartial || got.Region != "JP" {
		t.Fatal("partial", got)
	}
	mode = "blocked"
	if got := mediaCheckNetflix(ctx, client); got.Status != model.MediaStatusBlocked {
		t.Fatal("blocked", got)
	}
}

func TestMediaCheckOtherServices(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/disney", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/en-gb/", http.StatusFound)
	})
	mux.HandleFunc("/en-gb/", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("welcome")) })
	mux.HandleFunc("/premium", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"GL":"JP"} YouTube Premium`))
	})
	mux.HandleFunc("/tiktok", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "store-country-code=sg; Path=/")
		w.Write([]byte("ok"))
	})
	mux.HandleFunc("/api", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) })
	mux.HandleFunc("/trace", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("fl=x\nloc=DE\n")) })
	defer stubMedia(t, mux)()
	ctx := context.Background()
	follow := mediaClient("tcp4", true)
	noFollow := mediaClient("tcp4", false)

	if got := mediaCheckDisney(ctx, follow); got.Status != model.MediaStatusFull || got.Region != "GB" {
		t.Fatal("disney", got)
	}
	if got := mediaCheckYouTube(ctx, follow); got.Status != model.MediaStatusFull || got.Region != "JP" {
		t.Fatal("youtube", got)
	}
	if got := mediaCheckTikTok(ctx, noFollow); got.Status != model.MediaStatusFull || got.Region != "SG" {
		t.Fatal("tiktok", got)
	}
	if got := mediaCheckChatGPT(ctx, follow); got.Status != model.MediaStatusFull || got.Region != "DE" {
		t.Fatal("chatgpt", got)
	}
}

func TestMediaCheckBlockedAndUnreachable(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/disney", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("Disney+ is not available in your region"))
	})
	mux.HandleFunc("/api", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) })
	mux.HandleFunc("/trace", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("loc=RU\n")) })
	defer stubMedia(t, mux)()
	ctx := context.Background()
	follow := mediaClient("tcp4", true)

	if got := mediaCheckDisney(ctx, follow); got.Status != model.MediaStatusBlocked {
		t.Fatal("disney blocked", got)
	}
	if got := mediaCheckChatGPT(ctx, follow); got.Status != model.MediaStatusBlocked || got.Region != "RU" {
		t.Fatal("chatgpt blocked", got)
	}
	dead := mediaClient("tcp4", true)
	mediaNetflixTitleURL = "http://127.0.0.1:1/title"
	if got := mediaCheckNetflix(ctx, dead); got.Status != model.MediaStatusUnreachable {
		t.Fatal("netflix unreachable", got)
	}
}
