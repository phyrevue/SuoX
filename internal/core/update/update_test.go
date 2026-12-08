package update

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type releaseTransport func(*http.Request) (*http.Response, error)

func (transport releaseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func response(body io.Reader) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(body)}
}

func TestCheckStableRelease(t *testing.T) {
	for _, tc := range []struct {
		name      string
		current   string
		body      string
		available bool
		wantError bool
	}{
		{"newer numerically", "0.9.0", `{"tag_name":"v0.10.0"}`, true, false},
		{"same", "0.10.0", `{"tag_name":"v0.10.0"}`, false, false},
		{"older", "0.10.0", `{"tag_name":"v0.9.0"}`, false, false},
		{"prerelease", "0.10.0", `{"tag_name":"v0.11.0-rc.1","prerelease":true}`, false, true},
		{"draft", "0.10.0", `{"tag_name":"v0.11.0","draft":true}`, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := New(tc.current)
			service.client.Transport = releaseTransport(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() != releaseAPI || req.Header.Get("User-Agent") != "SuoX/"+tc.current {
					t.Fatalf("unexpected release request: %s", req.URL)
				}
				return response(strings.NewReader(tc.body)), nil
			})
			info, err := service.Check(context.Background())
			if (err != nil) != tc.wantError || info.Available != tc.available || info.InstallPath != "" {
				t.Fatalf("Check() = %+v, %v", info, err)
			}
		})
	}
}
