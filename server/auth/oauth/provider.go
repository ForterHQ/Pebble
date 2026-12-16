// Package oauth contains provider verification adapters. No identity is inferred
// from a third party's email; namespace and subject are the stable identity.
package oauth

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

type Config struct{ Provider, ClientID, Secret, Redirect string }
type Grant struct{ Code, Verifier, Nonce string }
type Identity struct{ Subject, Name, RevocationToken string }
type Adapter interface {
	Verify(context.Context, Config, Grant) (Identity, error)
}
type OIDC struct{ Client *http.Client }

func (o OIDC) client() *http.Client {
	if o.Client != nil {
		return o.Client
	}
	return &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
func readJSON(response *http.Response, out any) error {
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return errors.New("provider rejected request")
	}
	return json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(out)
}
func (o OIDC) Verify(ctx context.Context, c Config, g Grant) (Identity, error) {
	if c.Provider == "wechat" {
		return o.wechat(ctx, c, g)
	}
	endpoint := "https://oauth2.googleapis.com/token"
	issuer := "https://accounts.google.com"
	jwks := "https://www.googleapis.com/oauth2/v3/certs"
	if c.Provider == "apple" {
		endpoint = "https://appleid.apple.com/auth/token"
		issuer = "https://appleid.apple.com"
		jwks = "https://appleid.apple.com/auth/keys"
	} else if c.Provider != "google" {
		return Identity{}, errors.New("unsupported provider")
	}
	values := url.Values{"grant_type": {"authorization_code"}, "code": {g.Code}, "client_id": {c.ClientID}}
	if c.Secret != "" {
		values.Set("client_secret", c.Secret)
	}
	if c.Redirect != "" {
		values.Set("redirect_uri", c.Redirect)
	}
	if c.Provider == "google" {
		values.Set("code_verifier", g.Verifier)
	}
	request, err := http.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(values.Encode()))
	if err != nil {
		return Identity{}, err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := o.client().Do(request)
	if err != nil {
		return Identity{}, err
	}
	var token struct {
		IDToken string `json:"id_token"`
		Refresh string `json:"refresh_token"`
	}
	if err = readJSON(response, &token); err != nil {
		return Identity{}, err
	}
	claims, err := o.verifyJWT(ctx, token.IDToken, issuer, c.ClientID, g.Nonce, jwks)
	if err != nil {
		return Identity{}, err
	}
	subject, _ := claims["sub"].(string)
	if subject == "" {
		return Identity{}, errors.New("missing subject")
	}
	name, _ := claims["name"].(string)
	return Identity{Subject: subject, Name: name, RevocationToken: token.Refresh}, nil
}
func (o OIDC) verifyJWT(ctx context.Context, encoded, issuer, audience, nonce, keysURL string) (jwt.MapClaims, error) {
	request, err := http.NewRequestWithContext(ctx, "GET", keysURL, nil)
	if err != nil {
		return nil, err
	}
	response, err := o.client().Do(request)
	if err != nil {
		return nil, err
	}
	var keys struct {
		Keys []struct{ Kid, Kty, Use, Alg, N, E string }
	}
	if err = readJSON(response, &keys); err != nil {
		return nil, err
	}
	claims := jwt.MapClaims{}
	_, err = jwt.ParseWithClaims(encoded, claims, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		for _, k := range keys.Keys {
			if k.Kid != kid || k.Kty != "RSA" || k.Use != "sig" || k.Alg != "" && k.Alg != "RS256" {
				continue
			}
			n, err := base64.RawURLEncoding.DecodeString(k.N)
			if err != nil {
				return nil, err
			}
			e, err := base64.RawURLEncoding.DecodeString(k.E)
			if err != nil || len(e) > 4 {
				return nil, errors.New("invalid RSA exponent")
			}
			exponent := new(big.Int).SetBytes(e).Int64()
			if exponent < 3 {
				return nil, errors.New("invalid exponent")
			}
			return &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(exponent)}, nil
		}
		return nil, errors.New("unknown signing key")
	}, jwt.WithValidMethods([]string{"RS256"}), jwt.WithExpirationRequired(), jwt.WithIssuer(issuer), jwt.WithAudience(audience), jwt.WithIssuedAt(), jwt.WithLeeway(30*time.Second))
	if err != nil {
		return nil, err
	}
	if claims["nonce"] != nonce || nonce == "" {
		return nil, errors.New("invalid flow nonce")
	}
	return claims, nil
}
func (o OIDC) wechat(ctx context.Context, c Config, g Grant) (Identity, error) {
	values := url.Values{"appid": {c.ClientID}, "secret": {c.Secret}, "code": {g.Code}, "grant_type": {"authorization_code"}}
	request, err := http.NewRequestWithContext(ctx, "GET", "https://api.weixin.qq.com/sns/oauth2/access_token?"+values.Encode(), nil)
	if err != nil {
		return Identity{}, err
	}
	response, err := o.client().Do(request)
	if err != nil {
		return Identity{}, err
	}
	var result struct {
		OpenID string `json:"openid"`
		Access string `json:"access_token"`
		Error  int    `json:"errcode"`
	}
	if err = readJSON(response, &result); err != nil {
		return Identity{}, err
	}
	if result.Error != 0 || result.OpenID == "" || result.Access == "" {
		return Identity{}, errors.New("invalid WeChat authorization")
	}
	return Identity{Subject: result.OpenID}, nil
}

// RevokeApple invalidates the provider credential before removing a binding.
func (o OIDC) RevokeApple(ctx context.Context, c Config, token string) error {
	values := url.Values{"client_id": {c.ClientID}, "client_secret": {c.Secret}, "token": {token}, "token_type_hint": {"refresh_token"}}
	request, err := http.NewRequestWithContext(ctx, "POST", "https://appleid.apple.com/auth/revoke", strings.NewReader(values.Encode()))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := o.client().Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return errors.New("Apple credential revocation failed")
	}
	return nil
}
