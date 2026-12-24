package service_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thedavidweng/immich-amazon-sync/internal/amazonlogin"
	"github.com/thedavidweng/immich-amazon-sync/internal/bridge"
	"github.com/thedavidweng/immich-amazon-sync/internal/config"
	"github.com/thedavidweng/immich-amazon-sync/internal/service"
)

const landing = "https://www.amazon.com/ap/maplanding?openid.oa2.authorization_code=one-time\n"

type fakeAmazon struct {
	mu       sync.Mutex
	calls    map[string]int
	accepted string
	renewal  int
	photos   int
	root     string
}

func (f *fakeAmazon) count(call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[call]
}

func fakeLogin(t *testing.T) *fakeAmazon {
	t.Helper()
	f := &fakeAmazon{calls: map[string]int{}, accepted: "fresh", renewal: 200, photos: 200, root: "root"}
	original := http.DefaultTransport
	http.DefaultTransport = transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == "127.0.0.1" {
			return original.RoundTrip(r)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		status, body := 200, "{}"
		sent := ""
		if r.Body != nil {
			data, _ := io.ReadAll(r.Body)
			sent = string(data)
		}
		switch call := r.URL.Host + r.URL.Path; {
		case call == "api.amazon.com/auth/register":
			f.calls["register"]++
			if !strings.Contains(sent, `"authorization_code":"one-time"`) {
				t.Error("register did not redeem the pasted code")
			}
			body = `{"response":{"success":{"tokens":{"bearer":{"refresh_token":"device-token"}}}}}`
		case call == "www.amazon.com/ap/exchangetoken/cookies":
			f.calls["renew"]++
			form, _ := url.ParseQuery(sent)
			if form.Get("domain") != ".amazon.com" || form.Get("source_token") == "" {
				t.Errorf("renewal form keys incomplete")
			}
			status = f.renewal
			body = `{"response":{"tokens":{"cookies":{".amazon.com":[{"Name":"session-id","Value":"s"},{"Name":"ubid-main","Value":"u"},{"Name":"at-main","Value":"\"fresh\""},{"Name":"x-main","Value":"unused"}]}}}}`
		case call == "api.amazon.com/auth/token":
			body = `{"access_token":"short"}`
		case call == "api.amazon.com/auth/deregister":
			f.calls["deregister"]++
			if r.Header.Get("x-amz-access-token") != "short" || !strings.Contains(sent, `"deregister_all_existing_accounts":false`) {
				t.Error("deregistration is not limited to this device")
			}
		case strings.HasSuffix(call, "/account/usage"):
			body = `{"lastCalculated":"2026-10-20T08:30:00.000Z","photo":{"billable":{"bytes":1,"count":1},"total":{"bytes":1,"count":1}},"video":{"billable":{"bytes":0,"count":0},"total":{"bytes":0,"count":0}},"other":{"billable":{"bytes":0,"count":0},"total":{"bytes":0,"count":0}}}`
		case strings.HasSuffix(call, "/nodes"):
			cookie, err := r.Cookie("at-main")
			if err != nil || cookie.Value != f.accepted {
				f.calls["rejected"]++
				status = 401
			} else {
				f.calls["accepted"]++
				status = f.photos
			}
			body = `{"data":[{"id":"` + f.root + `","isRoot":true,"kind":"FOLDER","status":"AVAILABLE","ownerId":"owner"}],"count":1}`
		default:
			t.Errorf("unexpected Amazon request: %s %s", r.Method, call)
		}
		return &http.Response{StatusCode: status, Request: r, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = original })
	return f
}

func loginConfig(t *testing.T) (config.Config, string) {
	t.Helper()
	cfg := remoteConfig(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/users/me"):
			_, _ = io.WriteString(w, `{"id":"22222222-2222-4222-8222-222222222222"}`)
		case r.URL.Path == "/api/server/version":
			_, _ = io.WriteString(w, `{"major":3,"minor":0,"patch":0}`)
		case r.URL.Path == "/api/albums":
			_, _ = io.WriteString(w, `[]`)
		case strings.HasPrefix(r.URL.Path, "/api/albums/"):
			_, _ = io.WriteString(w, `{"id":"`+albumID+`","albumName":"Private","assetCount":0}`)
		case r.URL.Path == "/api/search/metadata":
			_, _ = io.WriteString(w, `{"assets":{"items":[],"nextPage":null,"count":0}}`)
		default:
			http.NotFound(w, r)
		}
	})
	if err := os.MkdirAll(cfg.DataDir, 0700); err != nil {
		t.Fatal(err)
	}
	return cfg, amazonlogin.Path(cfg.DataDir, service.AccountHash(cfg.Accounts[0].ID))
}

func login(t *testing.T, cfg config.Config, pasted string) (bool, error) {
	t.Helper()
	attempt, err := amazonlogin.NewAttempt("us")
	if err != nil {
		t.Fatal(err)
	}
	return service.CompleteAmazonLogin(t.Context(), cfg, cfg.Accounts[0], attempt, pasted)
}

func saveSession(t *testing.T, path, cookie string, age time.Duration) {
	t.Helper()
	session := amazonlogin.Session{Region: "us", RefreshToken: "device-token",
		Cookie: "session-id=s; ubid-main=u; at-main=" + cookie, Renewed: time.Now().Add(-age)}
	if err := session.Save(path); err != nil {
		t.Fatal(err)
	}
}

func TestAmazonLoginSavesOnlyAProvenSession(t *testing.T) {
	f := fakeLogin(t)
	cfg, path := loginConfig(t)
	if saved, err := login(t, cfg, landing); err != nil || !saved {
		t.Fatalf("login: saved=%t err=%v", saved, err)
	}
	session, err := amazonlogin.Load(path)
	if err != nil || session.Cookie != "session-id=s; ubid-main=u; at-main=fresh" {
		t.Fatalf("saved session is not usable: err=%v", err)
	}
	info, err := os.Stat(path)
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0600) {
		t.Fatalf("login file is not private: %v %v", info.Mode(), err)
	}
	if err := service.AmazonLogout(t.Context(), cfg, cfg.Accounts[0]); err != nil || f.count("deregister") != 1 {
		t.Fatalf("logout: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("logout kept the login")
	}
}

func TestAmazonLoginRemovesADeviceThatPhotosRejects(t *testing.T) {
	f := fakeLogin(t)
	f.accepted = "something-else"
	cfg, path := loginConfig(t)
	saved, err := login(t, cfg, landing)
	if saved || service.Code(err) != bridge.Authentication {
		t.Fatalf("saved=%t code=%s", saved, service.Code(err))
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) || f.count("deregister") != 1 {
		t.Fatal("rejected device was kept")
	}
	if entries, _ := filepath.Glob(filepath.Join(cfg.DataDir, "*login*")); len(entries) != 0 {
		t.Fatal("login left files behind")
	}
}

func TestAmazonLoginRefusesForeignAddresses(t *testing.T) {
	f := fakeLogin(t)
	cfg, _ := loginConfig(t)
	for _, pasted := range []string{"", "one-time", strings.Replace(landing, "www.amazon.com", "amazon.example", 1), "https://www.amazon.com/ap/maplanding"} {
		if _, err := login(t, cfg, pasted); service.Code(err) != "amazon_login_address_invalid" {
			t.Fatalf("code=%s", service.Code(err))
		}
	}
	if f.count("register") != 0 {
		t.Fatal("contacted Amazon for an invalid address")
	}
}

func TestDoctorRenewsAnAgedSession(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cookie  string
		age     time.Duration
		renewal int
		renews  int
		code    string
	}{
		{"recent", "fresh", 6 * time.Hour, 200, 0, "ok"},
		{"aged", "stale", 13 * time.Hour, 200, 1, "ok"},
		{"outage keeps cached cookie", "fresh", 13 * time.Hour, 503, 1, "ok"},
		{"refusal keeps cached cookie", "fresh", 13 * time.Hour, 400, 1, "ok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fakeLogin(t)
			f.renewal = tc.renewal
			cfg, path := loginConfig(t)
			saveSession(t, path, tc.cookie, tc.age)
			report, _ := service.Diagnose(context.Background(), cfg, "")
			code := ""
			for _, check := range report.Accounts[0].Checks {
				if check.Name == "amazon_read" {
					code = check.Code
				}
			}
			if code != tc.code || f.count("renew") != tc.renews {
				t.Fatalf("amazon_read=%s renewals=%d", code, f.count("renew"))
			}
			if encoded, _ := json.Marshal(report); strings.Contains(string(encoded), "device-token") {
				t.Fatal("report exposed the device token")
			}
		})
	}
}

func TestSyncRenewsARejectedSession(t *testing.T) {
	f := fakeLogin(t)
	cfg, path := loginConfig(t)
	saveSession(t, path, "stale", 2*time.Hour)
	var logs strings.Builder
	runtime, err := service.Open(cfg, &logs)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = runtime.Close() }()
	for range 2 {
		_, err = runtime.Once(t.Context(), "")
	}
	if err != nil {
		t.Fatalf("sync did not recover: %v", err)
	}
	if f.count("renew") != 1 || f.count("rejected") == 0 {
		t.Fatalf("renewals=%d rejected=%d", f.count("renew"), f.count("rejected"))
	}
	if strings.Contains(logs.String(), "device-token") || strings.Contains(logs.String(), "at-main") {
		t.Fatal("logs exposed a credential")
	}
}

func openService(t *testing.T, cfg config.Config) *service.Service {
	t.Helper()
	runtime, err := service.Open(cfg, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close() })
	return runtime
}

func TestRefusedRenewalKeepsAWorkingCookieAndWaits(t *testing.T) {
	f := fakeLogin(t)
	f.renewal = 403
	cfg, path := loginConfig(t)
	saveSession(t, path, "fresh", 13*time.Hour)
	runtime := openService(t, cfg)
	for range 4 {
		if _, err := runtime.Once(t.Context(), ""); err != nil {
			t.Fatalf("a refused renewal stopped the sync: %v", err)
		}
	}
	if f.count("renew") != 1 || f.count("rejected") != 0 {
		t.Fatalf("renewals=%d rejected=%d", f.count("renew"), f.count("rejected"))
	}
	session, err := amazonlogin.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	session.RetryAt = time.Now().Add(-time.Minute)
	if err := session.Save(path); err != nil {
		t.Fatal(err)
	}
	f.renewal = 200
	if _, err := runtime.Once(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	session, err = amazonlogin.Load(path)
	if err != nil || f.count("renew") != 2 || session.Refused || !session.RetryAt.IsZero() {
		t.Fatalf("renewal did not recover: err=%v renewals=%d", err, f.count("renew"))
	}
}

func TestDeadDeviceFallsBackToTheCookieFileAndStaysThere(t *testing.T) {
	f := fakeLogin(t)
	f.renewal, f.accepted = 400, "test"
	cfg, path := loginConfig(t)
	saveSession(t, path, "stale", 13*time.Hour)
	runtime := openService(t, cfg)
	for range 2 {
		_, _ = runtime.Once(t.Context(), "")
	}
	rejected := f.count("rejected")
	for range 4 {
		if _, err := runtime.Once(t.Context(), ""); err != nil {
			t.Fatalf("cookie file was not used: %v", err)
		}
	}
	if f.count("rejected") != rejected || f.count("renew") != 1 {
		t.Fatalf("rejected=%d renewals=%d", f.count("rejected")-rejected, f.count("renew"))
	}
}

func TestLoginRefusesADifferentAmazonAccount(t *testing.T) {
	f := fakeLogin(t)
	cfg, path := loginConfig(t)
	saveSession(t, path, "fresh", time.Minute)
	runtime := openService(t, cfg)
	if _, err := runtime.Once(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f.root = "someone-else"
	if saved, err := login(t, cfg, landing); saved || service.Code(err) != "identity_mismatch" {
		t.Fatalf("saved=%t code=%s", saved, service.Code(err))
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) || f.count("deregister") != 1 {
		t.Fatal("the existing login was not kept")
	}
	f.root = "root"
	if saved, err := login(t, cfg, landing); err != nil || !saved {
		t.Fatalf("same account: saved=%t err=%v", saved, err)
	}
}

func TestUnconfirmedRequestsReachTheRunningService(t *testing.T) {
	fakeLogin(t)
	cfg, path := loginConfig(t)
	saveSession(t, path, "fresh", time.Minute)
	runtime := openService(t, cfg)
	if _, err := runtime.Once(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := service.RequestResend(t.Context(), cfg, cfg.Accounts[0], []string{"unknown"}, false); service.Code(err) != "unconfirmed_not_found" {
		t.Fatalf("code=%s", service.Code(err))
	}
	if count, err := service.RequestResend(t.Context(), cfg, cfg.Accounts[0], nil, true); err != nil || count != 0 {
		t.Fatalf("count=%d err=%v", count, err)
	}
	if err := service.RequestRecheck(cfg, cfg.Accounts[0]); err != nil {
		t.Fatal(err)
	}
	pending := func() int {
		files, _ := filepath.Glob(filepath.Join(cfg.DataDir, "*unconfirmed-*"))
		return len(files)
	}
	if pending() != 1 {
		t.Fatalf("request files=%d", pending())
	}
	if _, err := runtime.Once(t.Context(), ""); err != nil || pending() != 0 {
		t.Fatalf("request was not consumed: files=%d err=%v", pending(), err)
	}
}
