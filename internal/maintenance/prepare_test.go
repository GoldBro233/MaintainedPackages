package maintenance

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type coreRoundTripFunc func(*http.Request) (*http.Response, error)

func (fn coreRoundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return fn(request)
}

func TestPrepareUpstreamReleaseParsing(t *testing.T) {
	for _, tc := range []struct {
		label, body, prefix, want string
		status                    int
		invalid                   bool
	}{
		{"release", `{"tag_name":"v1.10.0","other":true}`, "v", "1.10.0", 200, false},
		{"literal-prefix", `{"tag_name":"release.1.2"}`, "release.", "1.2", 200, false},
		{"empty-prefix", `{"tag_name":"1.2"}`, "", "1.2", 200, false},
		{"wrong-prefix", `{"tag_name":"v1.2"}`, "release.", "", 200, true},
		{"wrong-version", `{"tag_name":"v1.2-rc1"}`, "v", "", 200, true},
		{"missing-tag", `{"name":"v1.2"}`, "v", "", 200, true},
		{"null-tag", `{"tag_name":null}`, "v", "", 200, true},
		{"numeric-tag", `{"tag_name":123}`, "v", "", 200, true},
		{"malformed", `{"tag_name":`, "v", "", 200, true},
		{"trailing-json", `{"tag_name":"v1.2"}{}`, "v", "", 200, true},
		{"not-found", `{"tag_name":"v1.2"}`, "v", "", 404, true},
		{"server-error", `{"tag_name":"v1.2"}`, "v", "", 500, true},
	} {
		t.Run(tc.label, func(t *testing.T) {
			requests := 0
			client := &http.Client{Transport: coreRoundTripFunc(func(request *http.Request) (*http.Response, error) {
				requests++
				if request.URL.String() != "https://api.github.com/repos/owner/repository/releases/latest" || request.Method != http.MethodGet {
					t.Fatalf("unexpected upstream request: %s %s", request.Method, request.URL)
				}
				if request.Header.Get("Authorization") != "" {
					t.Fatal("upstream request contains authorization")
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body)), Header: make(http.Header), Request: request}, nil
			})}
			service := &Service{client: client}
			version, err := service.latestVersion(context.Background(), Package{UpstreamRepo: "owner/repository", TagPrefix: tc.prefix})
			if requests != 1 {
				t.Fatalf("upstream requests = %d", requests)
			}
			if tc.invalid {
				if err == nil {
					t.Fatalf("accepted invalid release: %s", tc.body)
				}
			} else if err != nil || version != tc.want {
				t.Fatalf("release = %q, %v", version, err)
			}
		})
	}
}

func TestPrepareUpstreamRequestContextAndFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	service := &Service{client: &http.Client{Transport: coreRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Context().Err() != context.Canceled {
			t.Fatal("upstream request lost cancellation")
		}
		return nil, request.Context().Err()
	})}}
	if _, err := service.latestVersion(ctx, Package{UpstreamRepo: "owner/repo"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("upstream cancellation: %v", err)
	}
}

func TestPrepareRedirectReleaseParsing(t *testing.T) {
	const baseURL = "https://swupdate.example.com:1338/sslvpn/download?os=linux"
	const regex = `HillstoneSecureConnect_([0-9]+(?:\.[0-9]+)*)_[0-9a-f]+\.run$`
	cases := []struct {
		label, location, wantVer, wantURL string
		status                            int
		invalid                           bool
	}{
		{"absolute-302", "https://cdn.example.com/u/o_HillstoneSecureConnect_5.7.2.13000_abcd1234.run", "5.7.2.13000", "https://cdn.example.com/u/o_HillstoneSecureConnect_5.7.2.13000_abcd1234.run", http.StatusFound, false},
		{"relative-301", "/files/o_HillstoneSecureConnect_5.8.0.1_deadbeef.run", "5.8.0.1", "https://swupdate.example.com:1338/files/o_HillstoneSecureConnect_5.8.0.1_deadbeef.run", http.StatusMovedPermanently, false},
		{"not-redirect", "https://cdn.example.com/o_HillstoneSecureConnect_5.7.2.1_abcd.run", "", "", http.StatusOK, true},
		{"missing-location", "", "", "", http.StatusFound, true},
		{"non-https", "http://cdn.example.com/o_HillstoneSecureConnect_5.7.2.1_abcd.run", "", "", http.StatusFound, true},
		{"quote-in-url", "https://cdn.example.com/a'o_HillstoneSecureConnect_5.7.2.1_abcd.run", "", "", http.StatusFound, true},
		{"no-match", "https://cdn.example.com/other.run", "", "", http.StatusFound, true},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			client := &http.Client{Transport: coreRoundTripFunc(func(request *http.Request) (*http.Response, error) {
				if request.Method != http.MethodHead || request.URL.String() != baseURL {
					t.Fatalf("unexpected request: %s %s", request.Method, request.URL)
				}
				if request.Header.Get("Authorization") != "" {
					t.Fatal("upstream redirect request contains authorization")
				}
				headers := make(http.Header)
				if tc.location != "" {
					headers.Set("Location", tc.location)
				}
				return &http.Response{StatusCode: tc.status, Header: headers, Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
			})}
			svc := &Service{client: client}
			got, err := svc.latestRelease(context.Background(), Package{Name: "hillstone-scc-cli", UpstreamURL: baseURL, VersionRegex: regex})
			if tc.invalid {
				if err == nil {
					t.Fatalf("accepted invalid redirect case %s", tc.label)
				}
				return
			}
			if err != nil || got.Version != tc.wantVer || got.URL != tc.wantURL {
				t.Fatalf("got (%+v, %v), want (%s, %s)", got, err, tc.wantVer, tc.wantURL)
			}
		})
	}
}

func TestUpdatedPKGBUILDWithUpstreamURL(t *testing.T) {
	in := "pkgname=demo\npkgver=5.7.1.12488\npkgrel=3\n_upstream_url='https://cdn.example.com/old.run'\n"
	got, err := updatedPKGBUILD([]byte(in), "5.7.2.13000", "https://cdn.example.com/new.run")
	if err != nil {
		t.Fatal(err)
	}
	want := "pkgname=demo\npkgver=5.7.2.13000\npkgrel=1\n_upstream_url='https://cdn.example.com/new.run'\n"
	if string(got) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if _, err := updatedPKGBUILD([]byte("pkgver=1\npkgrel=1\n"), "2", "https://cdn.example.com/new.run"); err == nil {
		t.Fatal("expected error when _upstream_url assignment is missing")
	}
}
