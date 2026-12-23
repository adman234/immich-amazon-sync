// Package amazonlogin keeps an Amazon session alive through a registered device.
package amazonlogin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/thedavidweng/amazon-photos/pkg/aphotos"
	"github.com/thedavidweng/immich-amazon-sync/internal/bridge"
)

// Amazon has no public Photos login, so this uses the publicly documented
// device registration of the Audible iOS app.
const (
	deviceType      = "A2CZJZGLK2JJVM"
	appName         = "Audible"
	appVersion      = "4.60"
	osVersion       = "26.2"
	softwareVersion = "46000856"
	identifier      = "http://specs.openid.net/auth/2.0/identifier_select"
)

var markets = map[string]struct{ country, id string }{
	"com":    {"us", "AF2M0KC94RCEA"},
	"ca":     {"ca", "A2CQZ5RBY40XE"},
	"co.uk":  {"uk", "A2I9A3Q2GNFNGQ"},
	"de":     {"de", "AN7V1F1VY261K"},
	"fr":     {"fr", "A2728XDNODOQ8T"},
	"it":     {"it", "A2N7FU2W2BU2ZC"},
	"es":     {"es", "ALMIKO4SZCSAR"},
	"in":     {"in", "AJO3FBRUE6J4S"},
	"co.jp":  {"jp", "A1QAP3MOU4173J"},
	"com.au": {"au", "AN7EY7DTAW63G"},
	"com.br": {"br", "A10J1VAYUDTYRN"},
}

// Refusal reports which step failed without carrying any credential.
type Refusal struct {
	Step   string
	Status int
	Reason string
	err    error
}

func (r *Refusal) Error() string { return r.err.Error() }
func (r *Refusal) Unwrap() error { return r.err }

var client = &http.Client{
	Timeout:       30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Attempt is one sign-in; the link and the code redemption share its secrets.
type Attempt struct {
	region   aphotos.RegionConfig
	serial   string
	verifier string
}

func region(name string) (aphotos.RegionConfig, error) {
	rc, err := aphotos.ResolveRegion(aphotos.Region(name))
	if err != nil {
		return rc, errors.New("amazon_region_invalid")
	}
	if _, ok := markets[rc.Domain]; !ok {
		return rc, &bridge.Error{Code: bridge.Unsupported}
	}
	return rc, nil
}

func NewAttempt(regionName string) (*Attempt, error) {
	rc, err := region(regionName)
	if err != nil {
		return nil, err
	}
	serial, verifier := make([]byte, 16), make([]byte, 32)
	if _, err := rand.Read(serial); err != nil {
		return nil, err
	}
	if _, err := rand.Read(verifier); err != nil {
		return nil, err
	}
	return &Attempt{region: rc, serial: strings.ToUpper(hex.EncodeToString(serial)),
		verifier: base64.RawURLEncoding.EncodeToString(verifier)}, nil
}

func (a *Attempt) clientID() string { return hex.EncodeToString([]byte(a.serial + "#" + deviceType)) }

// URL is the Amazon page the user signs in on.
func (a *Attempt) URL() string {
	market := markets[a.region.Domain]
	challenge := sha256.Sum256([]byte(a.verifier))
	site := "https://www.amazon." + a.region.Domain
	return site + "/ap/signin?" + url.Values{
		"accountStatusPolicy":              {"P1"},
		"forceMobileLayout":                {"true"},
		"marketPlaceId":                    {market.id},
		"pageId":                           {"amzn_audible_ios"},
		"openid.assoc_handle":              {"amzn_audible_ios_" + market.country},
		"openid.claimed_id":                {identifier},
		"openid.identity":                  {identifier},
		"openid.mode":                      {"checkid_setup"},
		"openid.ns":                        {"http://specs.openid.net/auth/2.0"},
		"openid.ns.oa2":                    {"http://www.amazon.com/ap/ext/oauth/2"},
		"openid.ns.pape":                   {"http://specs.openid.net/extensions/pape/1.0"},
		"openid.oa2.client_id":             {"device:" + a.clientID()},
		"openid.oa2.code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"openid.oa2.code_challenge_method": {"S256"},
		"openid.oa2.response_type":         {"code"},
		"openid.oa2.scope":                 {"device_auth_access"},
		"openid.pape.max_auth_age":         {"0"},
		"openid.return_to":                 {site + "/ap/maplanding"},
	}.Encode()
}

func (a *Attempt) code(pasted string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(pasted))
	if err != nil || u.Scheme != "https" || u.Hostname() != "www.amazon."+a.region.Domain {
		return "", errors.New("amazon_login_address_invalid")
	}
	code := u.Query().Get("openid.oa2.authorization_code")
	if code == "" {
		return "", errors.New("amazon_login_address_invalid")
	}
	return code, nil
}

// Redeem registers the device and returns the unsaved session.
func (a *Attempt) Redeem(ctx context.Context, pasted string) (*Session, error) {
	code, err := a.code(pasted)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]any{
		"requested_token_type": []string{"bearer", "mac_dms", "website_cookies", "store_authentication_cookie"},
		"requested_extensions": []string{"device_info", "customer_info"},
		"cookies":              map[string]any{"website_cookies": []any{}, "domain": ".amazon." + a.region.Domain},
		"registration_data": map[string]string{
			"domain": "Device", "device_type": deviceType, "device_serial": a.serial,
			"device_name":  "%FIRST_NAME%%FIRST_NAME_POSSESSIVE_STRING%%DUPE_STRATEGY_1ST%Audible for iPhone",
			"device_model": "iPhone", "os_version": osVersion, "software_version": softwareVersion,
			"app_name": appName, "app_version": appVersion,
		},
		"auth_data": map[string]string{
			"client_id": a.clientID(), "client_domain": "DeviceLegacy", "authorization_code": code,
			"code_verifier": a.verifier, "code_algorithm": "SHA-256",
		},
	})
	if err != nil {
		return nil, err
	}
	var answer struct {
		Response struct {
			Success struct {
				Tokens struct {
					Bearer struct {
						Refresh string `json:"refresh_token"`
					} `json:"bearer"`
				} `json:"tokens"`
			} `json:"success"`
		} `json:"response"`
	}
	err = post(ctx, "register", "https://api.amazon."+a.region.Domain+"/auth/register", "application/json", "", body, &answer)
	if err != nil {
		return nil, err
	}
	refresh := answer.Response.Success.Tokens.Bearer.Refresh
	if refresh == "" {
		return nil, &Refusal{Step: "register", Status: http.StatusOK, err: &bridge.Error{Code: bridge.Protocol}}
	}
	return &Session{Region: string(a.region.Region), RefreshToken: refresh, Registered: time.Now().UTC()}, nil
}

func tokenForm(refresh, kind string) url.Values {
	return url.Values{
		"app_name": {appName}, "app_version": {appVersion},
		"source_token": {refresh}, "source_token_type": {"refresh_token"},
		"requested_token_type": {kind},
	}
}

// Renew trades the device token for fresh website cookies.
func (s *Session) Renew(ctx context.Context) error {
	rc, err := region(s.Region)
	if err != nil {
		return err
	}
	form := tokenForm(s.RefreshToken, "auth_cookies")
	form.Set("domain", ".amazon."+rc.Domain)
	var answer struct {
		Response struct {
			Tokens struct {
				Cookies map[string][]struct{ Name, Value string } `json:"cookies"`
			} `json:"tokens"`
		} `json:"response"`
	}
	err = post(ctx, "renew", "https://www.amazon."+rc.Domain+"/ap/exchangetoken/cookies",
		"application/x-www-form-urlencoded", "", []byte(form.Encode()), &answer)
	if err != nil {
		return err
	}
	values := map[string]string{}
	for _, list := range answer.Response.Tokens.Cookies {
		for _, cookie := range list {
			values[aphotos.CanonicalCookieKey(cookie.Name)] = strings.ReplaceAll(cookie.Value, `"`, "")
		}
	}
	pairs := make([]string, 0, len(rc.RequiredCookies))
	for _, name := range rc.RequiredCookies {
		value := values[name]
		if value == "" || strings.ContainsAny(value, ";\r\n") {
			return &Refusal{Step: "renew", Status: http.StatusOK, Reason: "missing " + name, err: &bridge.Error{Code: bridge.Protocol}}
		}
		pairs = append(pairs, name+"="+value)
	}
	s.Cookie, s.Renewed = strings.Join(pairs, "; "), time.Now().UTC()
	return nil
}

// Deregister removes this device, and only this device, from the account.
func (s *Session) Deregister(ctx context.Context) error {
	rc, err := region(s.Region)
	if err != nil {
		return err
	}
	api := "https://api.amazon." + rc.Domain
	var token struct {
		Access string `json:"access_token"`
	}
	err = post(ctx, "deregister", api+"/auth/token", "application/x-www-form-urlencoded", "",
		[]byte(tokenForm(s.RefreshToken, "access_token").Encode()), &token)
	if err != nil {
		return err
	}
	if token.Access == "" {
		return &Refusal{Step: "deregister", Status: http.StatusOK, err: &bridge.Error{Code: bridge.Protocol}}
	}
	var ignored any
	return post(ctx, "deregister", api+"/auth/deregister", "application/json", token.Access,
		[]byte(`{"deregister_all_existing_accounts":false}`), &ignored)
}

func post(ctx context.Context, step, target, contentType, access string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(string(body)))
	if err != nil {
		return &Refusal{Step: step, err: &bridge.Error{Code: bridge.Protocol}}
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")
	if access != "" {
		req.Header.Set("x-amz-access-token", access)
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &Refusal{Step: step, err: &bridge.Error{Code: bridge.Unavailable}}
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return &Refusal{Step: step, Status: resp.StatusCode, err: &bridge.Error{Code: bridge.Unavailable}}
	}
	if resp.StatusCode == http.StatusOK && json.Unmarshal(data, out) == nil {
		return nil
	}
	code := bridge.Protocol
	switch {
	case resp.StatusCode == http.StatusBadRequest, resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		code = bridge.Authentication
	case resp.StatusCode == http.StatusTooManyRequests:
		code = bridge.RateLimit
	case resp.StatusCode >= 500:
		code = bridge.Unavailable
	}
	return &Refusal{Step: step, Status: resp.StatusCode, Reason: reason(data), err: &bridge.Error{Code: code}}
}

func reason(data []byte) string {
	var answer struct {
		Response struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		} `json:"response"`
	}
	if json.Unmarshal(data, &answer) != nil {
		return ""
	}
	code := answer.Response.Error.Code
	if len(code) > 40 || strings.Trim(code, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz_") != "" {
		return ""
	}
	return code
}
