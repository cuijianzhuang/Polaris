package agent

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/miekg/dns"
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

func TestMediaCheckVia(t *testing.T) {
	old := viaDNSExchange
	defer func() { viaDNSExchange = old }()
	viaDNSExchange = func(ctx context.Context, server string, m *dns.Msg) (*dns.Msg, error) {
		if server == "127.0.0.1:1" {
			return nil, context.DeadlineExceeded
		}
		r := new(dns.Msg)
		r.SetReply(m)
		r.Answer = append(r.Answer, &dns.A{
			Hdr: dns.RR_Header{Name: m.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
			A:   net.ParseIP("203.0.113.7"),
		})
		return r, nil
	}
	dnsAddr := "198.51.100.7:1053"

	ctx := context.Background()
	answers, err := viaResolve(ctx, dnsAddr, "www.netflix.com", false)
	if err != nil || len(answers) != 1 || answers[0] != "203.0.113.7" {
		t.Fatalf("viaResolve: %v %v", answers, err)
	}
	// ExpectIP mismatch: classified as error before any egress probe.
	res, _ := mediaCheckViaOne(ctx, model.MediaViaTarget{Service: "netflix", Host: "127.0.0.1", DNS: dnsAddr, ExpectIP: "203.0.113.9"})
	if res.Status != model.MediaStatusError {
		t.Fatalf("mismatch: %+v", res)
	}
	// DNS leg ok, egress leg attempted (nothing listens on 443 here):
	// the service checker reports unreachable and the exit IP is the
	// resolver's answer.
	res, exit := mediaCheckViaOne(ctx, model.MediaViaTarget{Service: "netflix", Host: "127.0.0.1", DNS: dnsAddr, ExpectIP: "203.0.113.7"})
	if res.Status != model.MediaStatusUnreachable || exit != "203.0.113.7" {
		t.Fatalf("via netflix: %+v exit=%s", res, exit)
	}
	// Resolver down: unreachable with the DNS detail.
	res, _ = mediaCheckViaOne(ctx, model.MediaViaTarget{Service: "youtube", Host: "127.0.0.1", DNS: "127.0.0.1:1"})
	if res.Status != model.MediaStatusUnreachable || !strings.Contains(res.Detail, "DNS") {
		t.Fatalf("dns down: %+v", res)
	}
}

func TestMediaCheckBilibiliHBO(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "zone") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"country_code":852}}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	oldZone, oldMax := mediaBilibiliZoneURL, mediaMaxURL
	mediaBilibiliZoneURL, mediaMaxURL = srv.URL+"/x/web-interface/zone", srv.URL+"/"
	defer func() { mediaBilibiliZoneURL, mediaMaxURL = oldZone, oldMax }()

	ctx := context.Background()
	res := mediaCheckBilibili(ctx, mediaClient("tcp4", true))
	if res.Status != model.MediaStatusFull || res.Region != "HK" {
		t.Fatalf("bilibili HK: %+v", res)
	}
	res = mediaCheckHBO(ctx, mediaClient("tcp4", false))
	if res.Status != model.MediaStatusFull {
		t.Fatalf("hbo: %+v", res)
	}
}

func TestMediaCheckGenericProbe(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	defer ok.Close()
	blocked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }))
	defer blocked.Close()
	c := &http.Client{Timeout: 3 * time.Second}
	if r := mediaCheckGeneric(context.Background(), c, ok.URL); r.Status != model.MediaStatusFull {
		t.Fatalf("200 probe %+v", r)
	}
	if r := mediaCheckGeneric(context.Background(), c, blocked.URL); r.Status != model.MediaStatusBlocked {
		t.Fatalf("403 probe %+v", r)
	}
	if r := mediaCheckGeneric(context.Background(), c, "http://127.0.0.1:1/"); r.Status != model.MediaStatusUnreachable {
		t.Fatalf("dead probe %+v", r)
	}
}
