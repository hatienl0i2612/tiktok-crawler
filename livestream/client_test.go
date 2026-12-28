package livestream

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (function roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return function(request)
}

func arraysEqual(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index, value := range left {
		if value != right[index] {
			return false
		}
	}
	return true
}

func TestUsernameFromLiveURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		path string
		want string
	}{
		{name: "standard", path: "/@Example/live", want: "Example"},
		{name: "escaped", path: "/@name%20with%20spaces/LIVE", want: "name with spaces"},
		{name: "missing username", path: "/live", want: ""},
		{name: "not live", path: "/@example/video/123", want: ""},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			parsed, err := url.Parse("https://www.tiktok.com" + test.path)
			if err != nil {
				t.Fatalf("parse fixture URL: %v", err)
			}
			if got := usernameFromLiveURL(parsed); got != test.want {
				t.Fatalf("usernameFromLiveURL() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestParseSIGIState(t *testing.T) {
	t.Parallel()

	html := []byte(`<html><script type="application/json" id="SIGI_STATE">
		{"LiveRoom":{"liveRoomUserInfo":{"user":{"id":"42","uniqueId":"example","avatarThumb":"https://cdn.example/thumb.jpg"},"liveRoom":{"title":"Test room","coverUrl":"https://cdn.example/cover.jpg"}}}}
	</script></html>`)
	info, err := parseSIGIState(html)
	if err != nil {
		t.Fatalf("parse SIGI_STATE: %v", err)
	}
	if info.User.ID != "42" || info.User.UniqueID != "example" || info.LiveRoom.Title != "Test room" {
		t.Fatalf("unexpected room info: %+v", info)
	}
	if info.LiveRoom.CoverURL != "https://cdn.example/cover.jpg" || info.User.AvatarThumb != "https://cdn.example/thumb.jpg" {
		t.Fatalf("unexpected cover/avatar fields: %+v", info)
	}

	for name, body := range map[string][]byte{
		"missing": []byte(`<html></html>`),
		"invalid": []byte(`<script id="SIGI_STATE">{</script>`),
		"no user": []byte(`<script id="SIGI_STATE">{"LiveRoom":{"liveRoomUserInfo":{}}}</script>`),
	} {
		name, body := name, body
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := parseSIGIState(body); err == nil {
				t.Fatal("parseSIGIState() unexpectedly succeeded")
			}
		})
	}
}

func TestNewClientUsesLiveDefaults(t *testing.T) {
	t.Parallel()

	client, err := NewClient(ClientOptions{Cookie: " Cookie: session=abc ", UserAgent: " test-agent "})
	if err != nil {
		t.Fatalf("create client: %v", err)
	}
	if client.session.UserAgent() != "test-agent" || client.session.CookieValue("session") != "abc" {
		t.Fatalf("unexpected session configuration")
	}
}

func TestResolveLiveRoom(t *testing.T) {
	t.Parallel()

	streamData := mustStreamData(t, "h264", "origin", "https://pull-hls.tiktokcdn.com/live.m3u8")
	apiBody, err := json.Marshal(apiResponse{Data: roomInfo{
		User:  wireUser{ID: "42", UniqueID: "Example", Nickname: "Example User", RoomID: "99", Status: 2, AvatarThumb: "https://cdn.example/thumb.jpg", AvatarMedium: "https://cdn.example/medium.jpg", AvatarLarger: "https://cdn.example/large.jpg"},
		Stats: wireStats{FollowerCount: 100},
		LiveRoom: wireLiveRoom{
			Title:          "Fixture room",
			Status:         2,
			StartTime:      1_700_000_000,
			StreamID:       "stream-1",
			CoverURL:       "https://cdn.example/cover.jpg",
			SquareCoverURL: "https://cdn.example/cover-square.jpg",
			StreamData:     streamContainer{PullData: pullData{StreamData: streamData}},
			Stats:          wireLiveStats{EnterCount: 25, UserCount: 10},
		},
	}})
	if err != nil {
		t.Fatalf("marshal API fixture: %v", err)
	}

	client, err := NewClient(ClientOptions{})
	if err != nil {
		t.Fatalf("create client: %v", err)
	}
	client.session.HTTPClient().Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		var body []byte
		switch request.URL.Path {
		case "/@example/live":
			body = []byte(`<script id="SIGI_STATE">{"LiveRoom":{"liveRoomUserInfo":{"user":{"id":"page","uniqueId":"example"}}}}</script>`)
		case "/api-live/user/room":
			query := request.URL.Query()
			if query.Get("uniqueId") != "example" || query.Get("aid") != "1988" || query.Get("sourceType") != "54" || query.Get("staleTime") != "600000" {
				t.Fatalf("unexpected room query: %v", query)
			}
			body = apiBody
		default:
			return nil, errors.New("unexpected request: " + request.URL.String())
		}
		return &http.Response{
			StatusCode:    http.StatusOK,
			Status:        "200 OK",
			Header:        make(http.Header),
			Body:          io.NopCloser(strings.NewReader(string(body))),
			ContentLength: int64(len(body)),
			Request:       request,
		}, nil
	})

	result, err := client.Resolve(context.Background(), "https://www.tiktok.com/@example/live")
	if err != nil {
		t.Fatalf("resolve live room: %v", err)
	}
	if result.Source != "api-live/user/room" || result.User.ID != "42" || !result.Live.IsLive {
		t.Fatalf("unexpected result: %+v", result)
	}
	if result.Live.StartTime == nil || !result.Live.StartTime.Equal(time.Unix(1_700_000_000, 0).UTC()) {
		t.Fatalf("unexpected start time: %v", result.Live.StartTime)
	}
	if result.Live.Cover != "https://cdn.example/cover.jpg" || result.Live.SquareCover != "https://cdn.example/cover-square.jpg" {
		t.Fatalf("unexpected live cover: cover=%q square=%q", result.Live.Cover, result.Live.SquareCover)
	}
	if !arraysEqual(result.User.AvatarURLs, []string{"https://cdn.example/large.jpg", "https://cdn.example/medium.jpg", "https://cdn.example/thumb.jpg"}) {
		t.Fatalf("unexpected avatar URLs: %+v", result.User.AvatarURLs)
	}
	if len(result.Streams) != 1 || result.Streams[0].Protocol != "hls" {
		t.Fatalf("unexpected streams: %+v", result.Streams)
	}
}

func TestResolveLiveRoomChecksCurrentState(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		state     string
		wantError string
	}{
		{"offline", `"status":4`, "offline"},
		{"paused", `"status":3`, "paused"},
		{"subscriber only", `"status":2,"liveSubOnly":"1"`, "subscription"},
		{"paid event", `"status":2,"paidEvent":{"paid_type":1}`, "paid event"},
		{"API unavailable", "", ""},
		{"different account", `"status":2`, "different LIVE account"},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, err := NewClient(ClientOptions{})
			if err != nil {
				t.Fatal(err)
			}
			const room = `{"user":{"uniqueId":"example"},"liveRoom":{STATUS,"streamData":{"pull_data":{"stream_data":"{\"data\":{\"origin\":{\"main\":{\"hls\":\"https://cdn.example/live.m3u8\"}}}}"}}}}`
			client.session.HTTPClient().Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
				body := `<script id="SIGI_STATE">{"LiveRoom":{"liveRoomUserInfo":` + strings.Replace(room, "STATUS", `"status":2`, 1) + `}}</script>`
				if request.URL.Path == "/api-live/user/room" {
					body = `{"statusCode":19881007}`
					if test.state != "" {
						body = `{"data":` + strings.Replace(room, "STATUS", test.state, 1) + `}`
					}
				}
				if test.name == "different account" {
					body = strings.Replace(body, `"uniqueId":"example"`, `"uniqueId":"other"`, 1)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
			})
			result, err := client.Resolve(context.Background(), "https://www.tiktok.com/@example/live")
			if test.wantError == "" {
				if err != nil || result.Source != "SIGI_STATE" || len(result.Streams) != 1 {
					t.Fatalf("fallback result=%+v error=%v", result, err)
				}
			} else if result != nil || err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("result=%+v error=%v, want %q", result, err, test.wantError)
			}
		})
	}
}

func TestResolveError(t *testing.T) {
	t.Parallel()

	err := resolveError(errors.New("page failed"), nil, errors.New("API failed"))
	if !strings.Contains(err.Error(), "live page: page failed") || !strings.Contains(err.Error(), "room API: API failed") {
		t.Fatalf("unexpected error: %v", err)
	}
}
