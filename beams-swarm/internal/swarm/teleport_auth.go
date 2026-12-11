package swarm

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// Teleport app access adds this signed identity to every request it forwards
// to a published dashboard, including requests from researcher Beams.
const teleportJWTHeader = "Teleport-Jwt-Assertion"

const (
	teleportClockSkew   = time.Minute
	teleportKeyRefetch  = 30 * time.Second
	teleportJWKSMaxSize = 256 << 10
)

// teleportAuth admits the swarm owner (user) while they hold one of the
// operator roles. A nil *teleportAuth refuses every Teleport request.
type teleportAuth struct {
	issuer  string
	jwksURL string
	user    string
	roles   []string
	client  *http.Client
	now     func() time.Time

	mu      sync.Mutex
	keys    map[string]crypto.PublicKey
	fetched time.Time
}

type teleportIdentity struct {
	User   string
	Roles  []string
	Traits map[string][]string
	// Granted lists the operator roles that admitted this user.
	Granted []string
}

type teleportIdentityKey struct{}

// loadTeleportAuth uses the runtime swarm record written by swarm init. If the
// dashboard is started manually, it falls back to the active tsh profile.
func loadTeleportAuth() *teleportAuth {
	var profile TeleportProfile
	if rec, err := LoadSwarmRecord(); err == nil {
		profile = TeleportProfile{Proxy: rec.Proxy, Cluster: rec.Cluster, User: rec.Owner}
	}
	if strings.TrimSpace(profile.Proxy) == "" || strings.TrimSpace(profile.User) == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		discovered, err := ActiveTeleportProfile(ctx, profile.Proxy, profile.User)
		if err == nil {
			profile = discovered
		} else if strings.TrimSpace(profile.Proxy) == "" {
			profile.Proxy = strings.TrimSpace(os.Getenv("TELEPORT_PROXY"))
		}
	}
	return newTeleportAuth(profile)
}

func newTeleportAuth(profile TeleportProfile) *teleportAuth {
	profile.Proxy = strings.TrimSpace(profile.Proxy)
	profile.Cluster = strings.TrimSpace(profile.Cluster)
	profile.User = strings.TrimSpace(profile.User)
	if profile.Proxy == "" {
		return nil
	}
	issuer := profile.Cluster
	if issuer == "" {
		issuer = clusterFromProxy(profile.Proxy)
	}
	return &teleportAuth{
		issuer:  issuer,
		jwksURL: "https://" + profile.Proxy + "/.well-known/jwks.json",
		user:    profile.User,
		roles:   []string{DefaultOperatorRole},
		client:  &http.Client{Timeout: 5 * time.Second},
		now:     time.Now,
	}
}

// middleware passes requests without a Teleport identity through unchanged and
// refuses Teleport requests from anyone but the owner as an operator.
func (a *teleportAuth) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := r.Header.Get(teleportJWTHeader)
		if token == "" {
			next.ServeHTTP(w, r)
			return
		}
		// Researcher transport authenticates the owner and capability itself.
		if strings.HasPrefix(r.URL.Path, "/api/agent/") {
			next.ServeHTTP(w, r)
			return
		}
		if a == nil || len(a.roles) == 0 {
			http.Error(w, "This dashboard could not establish Teleport operator authentication.", http.StatusForbidden)
			return
		}
		id, err := a.verify(r.Context(), token)
		if err != nil {
			http.Error(w, "Teleport identity could not be verified.", http.StatusUnauthorized)
			return
		}
		if delegatedBeamIdentity(id) {
			http.Error(w, "Beam workload identities cannot use operator routes.", http.StatusForbidden)
			return
		}
		// Beam apps are reachable across the tenant, so a role alone is not enough.
		if !sameOwner(id.User, a.user) {
			http.Error(w, fmt.Sprintf("%s is not the owner of this swarm.", id.User), http.StatusForbidden)
			return
		}
		for _, role := range id.Roles {
			if slices.Contains(a.roles, role) && !slices.Contains(id.Granted, role) {
				id.Granted = append(id.Granted, role)
			}
		}
		if len(id.Granted) == 0 {
			http.Error(w, fmt.Sprintf("%s needs one of these Teleport roles: %s.", id.User, strings.Join(a.roles, ", ")), http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), teleportIdentityKey{}, id)))
	})
}

func delegatedBeamIdentity(id teleportIdentity) bool {
	for _, key := range []string{beamIDTrait, beamAliasTrait} {
		if len(id.Traits[key]) > 0 {
			return true
		}
	}
	return false
}

func teleportOperator(r *http.Request) (teleportIdentity, bool) {
	id, ok := r.Context().Value(teleportIdentityKey{}).(teleportIdentity)
	return id, ok
}

type teleportClaims struct {
	Issuer   string              `json:"iss"`
	Username string              `json:"username"`
	Roles    []string            `json:"roles"`
	Traits   map[string][]string `json:"traits,omitempty"`
	Expires  *float64            `json:"exp"`
	NotYet   *float64            `json:"nbf"`
}

// verify checks the signature against the cluster's published keys, the
// issuer and the validity window. The audience is the app's internal address,
// which the dashboard cannot know, so it is not checked.
func (a *teleportAuth) verify(ctx context.Context, token string) (teleportIdentity, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return teleportIdentity{}, errors.New("malformed token")
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := decodeSegment(parts[0], &header); err != nil {
		return teleportIdentity{}, err
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return teleportIdentity{}, err
	}
	key, err := a.key(ctx, header.Kid)
	if err != nil {
		return teleportIdentity{}, err
	}
	if err := verifySignature(header.Alg, key, parts[0]+"."+parts[1], sig); err != nil {
		return teleportIdentity{}, err
	}
	var c teleportClaims
	if err := decodeSegment(parts[1], &c); err != nil {
		return teleportIdentity{}, err
	}
	now := a.now()
	switch {
	case c.Issuer != a.issuer:
		return teleportIdentity{}, fmt.Errorf("issuer %q", c.Issuer)
	case c.Expires == nil || now.After(unixTime(*c.Expires).Add(teleportClockSkew)):
		return teleportIdentity{}, errors.New("expired")
	case c.NotYet != nil && now.Add(teleportClockSkew).Before(unixTime(*c.NotYet)):
		return teleportIdentity{}, errors.New("not valid yet")
	case strings.TrimSpace(c.Username) == "":
		return teleportIdentity{}, errors.New("no username")
	}
	return teleportIdentity{User: c.Username, Roles: c.Roles, Traits: c.Traits}, nil
}

func verifySignature(alg string, key crypto.PublicKey, signed string, sig []byte) error {
	sum := sha256.Sum256([]byte(signed))
	switch alg {
	case "ES256":
		k, ok := key.(*ecdsa.PublicKey)
		if !ok || k.Curve != elliptic.P256() || len(sig) != 64 {
			return errors.New("bad ES256 key or signature")
		}
		r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
		if !ecdsa.Verify(k, sum[:], r, s) {
			return errors.New("bad signature")
		}
		return nil
	case "RS256":
		k, ok := key.(*rsa.PublicKey)
		if !ok {
			return errors.New("bad RS256 key")
		}
		return rsa.VerifyPKCS1v15(k, crypto.SHA256, sum[:], sig)
	}
	return fmt.Errorf("algorithm %q", alg)
}

// key returns the signing key for kid, refetching the key set at most every
// teleportKeyRefetch so unknown key IDs cannot flood the proxy.
func (a *teleportAuth) key(ctx context.Context, kid string) (crypto.PublicKey, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if k, ok := a.keys[kid]; ok {
		return k, nil
	}
	if !a.fetched.IsZero() && a.now().Sub(a.fetched) < teleportKeyRefetch {
		return nil, fmt.Errorf("unknown key %q", kid)
	}
	a.fetched = a.now()
	keys, err := a.fetchKeys(ctx)
	if err != nil {
		return nil, err
	}
	a.keys = keys
	if k, ok := keys[kid]; ok {
		return k, nil
	}
	return nil, fmt.Errorf("unknown key %q", kid)
}

func (a *teleportAuth) fetchKeys(ctx context.Context) (map[string]crypto.PublicKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.jwksURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch %s: %s", a.jwksURL, resp.Status)
	}
	var set struct {
		Keys []struct {
			Kty string `json:"kty"`
			Kid string `json:"kid"`
			Crv string `json:"crv"`
			X   string `json:"x"`
			Y   string `json:"y"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, teleportJWKSMaxSize)).Decode(&set); err != nil {
		return nil, fmt.Errorf("parse %s: %w", a.jwksURL, err)
	}
	keys := map[string]crypto.PublicKey{}
	for _, k := range set.Keys {
		switch {
		case k.Kty == "EC" && k.Crv == "P-256":
			x, xerr := decodeBigInt(k.X)
			y, yerr := decodeBigInt(k.Y)
			if xerr != nil || yerr != nil {
				continue
			}
			pub := &ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}
			if !pub.Curve.IsOnCurve(x, y) {
				continue
			}
			keys[k.Kid] = pub
		case k.Kty == "RSA":
			n, nerr := decodeBigInt(k.N)
			e, eerr := decodeBigInt(k.E)
			if nerr != nil || eerr != nil || !e.IsInt64() || n.BitLen() < 2048 {
				continue
			}
			keys[k.Kid] = &rsa.PublicKey{N: n, E: int(e.Int64())}
		}
	}
	return keys, nil
}

func decodeSegment(seg string, v any) error {
	data, err := base64.RawURLEncoding.DecodeString(seg)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

func decodeBigInt(s string) (*big.Int, error) {
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
	if err != nil {
		return nil, err
	}
	return new(big.Int).SetBytes(data), nil
}

func unixTime(sec float64) time.Time {
	return time.Unix(int64(sec), 0)
}
