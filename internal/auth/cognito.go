package auth

// Cognito JWT verification is intentionally independent of AWS SDK clients:
// Cognito publishes a signed JWKS, while the backend validates every claim
// locally and never trusts an identity supplied by the request body.
import (
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"rui/internal/identity"
)

type CognitoVerifier struct {
	Issuer, ClientID, JWKSURL string
	HTTP                      *http.Client
	mu                        sync.Mutex
	keys                      map[string]*rsa.PublicKey
	loaded                    time.Time
}

func NewCognitoVerifier(issuer, clientID string) (*CognitoVerifier, error) {
	issuer = strings.TrimRight(strings.TrimSpace(issuer), "/")
	if issuer == "" || clientID == "" {
		return nil, errors.New("cognito issuer and client id required")
	}
	return &CognitoVerifier{Issuer: issuer, ClientID: clientID, JWKSURL: issuer + "/.well-known/jwks.json", HTTP: &http.Client{Timeout: 5 * time.Second}}, nil
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
}
type jwtClaims struct {
	Iss      string `json:"iss"`
	Sub      string `json:"sub"`
	Aud      string `json:"aud"`
	ClientID string `json:"client_id"`
	TokenUse string `json:"token_use"`
	Exp      int64  `json:"exp"`
	Iat      int64  `json:"iat"`
}

func (v *CognitoVerifier) Verify(ctx context.Context, token string) (identity.Principal, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return identity.Principal{}, errors.New("malformed jwt")
	}
	decode := func(s string, dst any) error {
		b, e := base64.RawURLEncoding.DecodeString(s)
		if e != nil {
			return e
		}
		return json.Unmarshal(b, dst)
	}
	var h jwtHeader
	var c jwtClaims
	if err := decode(parts[0], &h); err != nil || h.Alg != "RS256" || h.Kid == "" || decode(parts[1], &c) != nil {
		return identity.Principal{}, errors.New("invalid jwt claims")
	}
	if c.Iss != v.Issuer || c.Sub == "" || c.Exp <= time.Now().Unix() || (c.TokenUse != "access" && c.TokenUse != "id") {
		return identity.Principal{}, errors.New("jwt claim validation failed")
	}
	if c.TokenUse == "access" {
		if c.ClientID != v.ClientID {
			return identity.Principal{}, errors.New("wrong client")
		}
	} else if c.Aud != v.ClientID {
		return identity.Principal{}, errors.New("wrong audience")
	}
	key, err := v.key(ctx, h.Kid)
	if err != nil {
		return identity.Principal{}, err
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return identity.Principal{}, errors.New("invalid signature")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err = rsa.VerifyPKCS1v15(key, cryptoHashSHA256, digest[:], sig); err != nil {
		return identity.Principal{}, errors.New("invalid signature")
	}
	return identity.Principal{Issuer: c.Iss, Subject: c.Sub}, nil
}

const cryptoHashSHA256 = 5 // crypto.SHA256 without importing the full hash registry

type jwks struct {
	Keys []struct {
		Kty string `json:"kty"`
		Kid string `json:"kid"`
		N   string `json:"n"`
		E   string `json:"e"`
	} `json:"keys"`
}

func (v *CognitoVerifier) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.keys != nil && time.Since(v.loaded) < 10*time.Minute {
		if k := v.keys[kid]; k != nil {
			return k, nil
		}
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, v.JWKSURL, nil)
	res, err := v.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, errors.New("jwks unavailable")
	}
	var set jwks
	if err = json.NewDecoder(res.Body).Decode(&set); err != nil {
		return nil, err
	}
	keys := make(map[string]*rsa.PublicKey)
	for _, k := range set.Keys {
		if k.Kty != "RSA" || k.Kid == "" {
			continue
		}
		n, e1 := base64.RawURLEncoding.DecodeString(k.N)
		eb, e2 := base64.RawURLEncoding.DecodeString(k.E)
		if e1 != nil || e2 != nil {
			continue
		}
		e := 0
		for _, b := range eb {
			e = e*256 + int(b)
		}
		if e == 0 {
			continue
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: e}
	}
	v.keys, v.loaded = keys, time.Now()
	if k := keys[kid]; k != nil {
		return k, nil
	}
	return nil, errors.New("unknown jwk")
}
