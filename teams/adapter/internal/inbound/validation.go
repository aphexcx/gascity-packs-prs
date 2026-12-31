package inbound

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Published Microsoft Graph change notification service, independent of
// the app registration used by this box.
const graphPublisher = "0bf30f3b-4a52-48df-9a82-234910c4a086"
const signingKeys = "https://login.microsoftonline.com/common/discovery/keys"

type keySet struct {
	endpoint string
	fetched  time.Time
	keys     map[string]*rsa.PublicKey
}

func (k *keySet) lookup(ctx context.Context, now time.Time, id string) (*rsa.PublicKey, error) {
	if now.Sub(k.fetched) >= time.Hour || (k.keys[id] == nil && now.Sub(k.fetched) > time.Minute) {
		var doc struct {
			Keys []struct{ Kid, Kty, N, E, Use string }
		}
		if err := request(ctx, "GET", k.endpoint, "", nil, &doc); err != nil {
			return nil, errRemote
		}
		keys := map[string]*rsa.PublicKey{}
		for _, j := range doc.Keys {
			if j.Kty != "RSA" || j.Kid == "" || (j.Use != "" && j.Use != "sig") {
				continue
			}
			n, e1 := base64.RawURLEncoding.DecodeString(j.N)
			e, e2 := base64.RawURLEncoding.DecodeString(j.E)
			if e1 != nil || e2 != nil || len(n) < 256 || len(e) > 4 {
				continue
			}
			keys[j.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
		}
		if len(keys) == 0 {
			return nil, errRemote
		}
		k.keys, k.fetched = keys, now
	}
	key := k.keys[id]
	if key == nil {
		return nil, errors.New("unknown signing key")
	}
	return key, nil
}

type claims struct {
	jwt.RegisteredClaims
	Tenant     string `json:"tid"`
	Version    string `json:"ver"`
	AppID      string `json:"appid"`
	Authorized string `json:"azp"`
}

// validate returns the check that failed, in fixed words, or "" for good
// tokens. Every token must verify against the same account used to create the
// subscription. For a token whose only fault is its end, it returns that too.
func (r *Reader) validate(ctx context.Context, tokens []string) (fault string, ended time.Time, err error) {
	// A null in the list is read as an empty text.
	if !slices.ContainsFunc(tokens, func(raw string) bool { return raw != "" }) {
		return tokenMissing, ended, nil
	}
	for _, raw := range tokens {
		c := &claims{}
		_, err := jwt.ParseWithClaims(raw, c, func(t *jwt.Token) (any, error) {
			id, _ := t.Header["kid"].(string)
			if id == "" {
				return nil, errors.New("missing key id")
			}
			return r.keys.lookup(ctx, r.now(), id)
		}, jwt.WithValidMethods([]string{"RS256"}), jwt.WithExpirationRequired(), jwt.WithTimeFunc(r.now), jwt.WithAudience(r.account.ClientID))
		// Keep the row on a signing-key server outage.
		if errors.Is(err, errRemote) {
			return "", ended, errRemote
		}
		if err != nil {
			if errors.Is(err, jwt.ErrTokenExpired) && !errors.Is(err, jwt.ErrTokenNotValidYet) && !errors.Is(err, jwt.ErrTokenInvalidAudience) {
				ended = c.ExpiresAt.Time
			}
			return tokenFault(err, c), ended, nil
		}
		if !r.ours(c.Tenant) {
			return tokenCompany, ended, nil
		}
		var publisher, issuer string
		switch c.Version {
		case "1.0":
			publisher, issuer = c.AppID, "https://sts.windows.net/"+r.company+"/"
		case "2.0":
			publisher, issuer = c.Authorized, "https://login.microsoftonline.com/"+r.company+"/v2.0"
		}
		if issuer == "" || !strings.EqualFold(c.Issuer, issuer) {
			return tokenIssuer, ended, nil
		}
		if publisher != graphPublisher {
			return "token publisher", ended, nil
		}
	}
	return "", ended, nil
}

// tokenFault names the check of the library that failed. Its own words may
// quote the token.
func tokenFault(err error, c *claims) string {
	switch {
	case errors.Is(err, jwt.ErrTokenUnverifiable), errors.Is(err, jwt.ErrTokenSignatureInvalid):
		return "token key or signature"
	case errors.Is(err, jwt.ErrTokenMalformed):
		return "token unreadable"
	case errors.Is(err, jwt.ErrTokenExpired), errors.Is(err, jwt.ErrTokenNotValidYet), c.ExpiresAt == nil:
		return tokenTime
	}
	return "token audience"
}

func (r *Reader) matches(state string) bool {
	match := subtle.ConstantTimeCompare([]byte(state), []byte(r.s.ClientState))
	for _, old := range r.s.Retiring {
		match |= subtle.ConstantTimeCompare([]byte(state), []byte(old.State))
	}
	return match == 1
}

type encrypted struct {
	EncryptionCertificateID, DataKey, Data, DataSignature string
}

// Graph uses OAEP-SHA1 for the one-time AES key. Authenticate ciphertext
// before CBC decryption. Never return a crypto error or plaintext in logs.
func (e encrypted) open(key *rsa.PrivateKey) (message, string) {
	var m message
	decode := base64.StdEncoding.DecodeString
	wrapped, a := decode(e.DataKey)
	data, b := decode(e.Data)
	signature, c := decode(e.DataSignature)
	if a != nil || b != nil || c != nil || len(data) == 0 || len(data)%aes.BlockSize != 0 {
		return m, "encoding"
	}
	secret, err := rsa.DecryptOAEP(sha1.New(), nil, key, wrapped, nil)
	if err != nil {
		return m, "key"
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(data)
	if !hmac.Equal(mac.Sum(nil), signature) {
		return m, "signature"
	}
	block, err := aes.NewCipher(secret)
	if err != nil {
		return m, "cipher"
	}
	cipher.NewCBCDecrypter(block, secret[:aes.BlockSize]).CryptBlocks(data, data)
	pad := int(data[len(data)-1])
	if pad == 0 || pad > aes.BlockSize {
		return m, "padding"
	}
	for _, v := range data[len(data)-pad:] {
		if int(v) != pad {
			return m, "padding"
		}
	}
	if json.Unmarshal(data[:len(data)-pad], &m) != nil {
		return m, "message"
	}
	return m, ""
}
