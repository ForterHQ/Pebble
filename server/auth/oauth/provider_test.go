package oauth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"github.com/golang-jwt/jwt/v5"
	"io"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(data any) *http.Response {
	b, _ := json.Marshal(data)
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(b)))}
}
func TestOIDCCodeExchangeAndClaimValidation(t *testing.T) {
	key, e := rsa.GenerateKey(rand.Reader, 2048)
	if e != nil {
		t.Fatal(e)
	}
	for _, provider := range []string{"apple", "google"} {
		t.Run(provider, func(t *testing.T) {
			issuer := "https://accounts.google.com"
			if provider == "apple" {
				issuer = "https://appleid.apple.com"
			}
			for _, bad := range []string{"", "nonce", "aud", "iss", "exp", "kid", "signature", "alg"} {
				t.Run(bad, func(t *testing.T) {
					claims := jwt.MapClaims{"iss": issuer, "aud": "app.client", "sub": "stable-user", "nonce": "flow-nonce", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix()}
					switch bad {
					case "nonce":
						claims["nonce"] = "wrong"
					case "aud":
						claims["aud"] = "other"
					case "iss":
						claims["iss"] = "https://evil.example"
					case "exp":
						claims["exp"] = time.Now().Add(-time.Hour).Unix()
					}
					token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
					token.Header["kid"] = "key1"
					if bad == "kid" {
						token.Header["kid"] = "other"
					}
					encoded, e := token.SignedString(key)
					if e != nil {
						t.Fatal(e)
					}
					if bad == "signature" {
						parts := strings.Split(encoded, ".")
						parts[2] = base64.RawURLEncoding.EncodeToString(make([]byte, 256))
						encoded = strings.Join(parts, ".")
					}
					if bad == "alg" {
						token = jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
						token.Header["kid"] = "key1"
						encoded, _ = token.SignedString([]byte("secret"))
					}
					client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
						if r.Method == "POST" {
							if e := r.ParseForm(); e != nil {
								t.Fatal(e)
							}
							if r.Form.Get("code") != "one-time-code" || r.Form.Get("client_id") != "app.client" {
								t.Fatal("bad code exchange")
							}
							if provider == "google" && r.Form.Get("code_verifier") != "pkce-verifier" {
								t.Fatal("missing PKCE")
							}
							return response(map[string]string{"id_token": encoded, "refresh_token": "revocable"}), nil
						}
						return response(map[string]any{"keys": []any{map[string]string{"kid": "key1", "kty": "RSA", "use": "sig", "alg": "RS256", "n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()), "e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())}}}), nil
					})}
					identity, e := (OIDC{Client: client}).Verify(context.Background(), Config{Provider: provider, ClientID: "app.client", Secret: "client-secret"}, Grant{Code: "one-time-code", Nonce: "flow-nonce", Verifier: "pkce-verifier"})
					if bad == "" {
						if e != nil || identity.Subject != "stable-user" || identity.RevocationToken != "revocable" {
							t.Fatal(identity, e)
						}
					} else if e == nil {
						t.Fatal("invalid claim accepted", bad)
					}
				})
			}
		})
	}
}
func TestWechatStableIdentityAndProviderErrors(t *testing.T) {
	for _, bad := range []bool{false, true} {
		client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host != "api.weixin.qq.com" || r.URL.Query().Get("appid") != "wx-app" || r.URL.Query().Get("code") != "code" {
				t.Fatal("bad WeChat exchange")
			}
			if bad {
				return response(map[string]any{"errcode": 40029}), nil
			}
			return response(map[string]string{"openid": "openid-1", "access_token": "token"}), nil
		})}
		identity, e := (OIDC{Client: client}).Verify(context.Background(), Config{Provider: "wechat", ClientID: "wx-app", Secret: "secret"}, Grant{Code: "code"})
		if bad && e == nil {
			t.Fatal("provider error accepted")
		}
		if !bad && (e != nil || identity.Subject != "openid-1") {
			t.Fatal(identity, e)
		}
	}
}
