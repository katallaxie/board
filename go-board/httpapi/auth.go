package httpapi

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"

	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	board "github.com/vercel/board/go-board"
)

// WhoIs is information returned by a trusted Tailscale LocalAPI WhoIs lookup.
// A request header alone is never accepted as proof of tailnet identity.
type WhoIs struct {
	Login string
	Name  string
}

// WhoIsFunc must resolve RemoteAddr using a trusted Tailscale control interface.
type WhoIsFunc func(context.Context, string) (WhoIs, error)

// OIDCIssuer is an explicitly trusted OIDC issuer. JWKSURL may be omitted to
// discover it from the issuer's HTTPS .well-known/openid-configuration document.
// Local marks a board-local issuer, whose subject is a local OS user.
type OIDCIssuer struct {
	Issuer  string
	JWKSURL string
	Local   bool
}

// IdentityFromClaims can map verified issuer claims into the board's identity
// and authorization model. If omitted, standard Vercel, GitHub, local, and
// generic OIDC subject identities are derived; non-local identities still need
// Authorize to supply effective permissions.
type IdentityFromClaims func(issuer string, claims map[string]any) (board.Identity, error)

// Authorize returns the permissions currently granted to a verified identity.
type Authorize func(context.Context, board.Identity) (board.Access, error)

// AuthenticateFunc is an integration point for hosts that already verify
// credentials. It must return only verified identity data.
type AuthenticateFunc func(context.Context, *http.Request) (board.Identity, error)

// AuthOptions configures trusted identity sources for Handler.
type AuthOptions struct {
	Audience        string
	Issuers         []OIDCIssuer
	Identity        IdentityFromClaims
	Authorize       Authorize
	WhoIs           WhoIsFunc
	Authenticate    AuthenticateFunc
	LocalUser       string
	AllowAnonymous  bool
}

type issuerKeys struct {
	mu      sync.Mutex
	keys    map[string]any
	expires time.Time
}

type authenticator struct {
	options AuthOptions
	keys    map[string]*issuerKeys
}

func newAuthenticator(options AuthOptions) *authenticator {
	keys := make(map[string]*issuerKeys, len(options.Issuers))
	for _, issuer := range options.Issuers {
		keys[issuer.Issuer] = &issuerKeys{}
	}
	return &authenticator{options: options, keys: keys}
}

func (a *authenticator) caller(r *http.Request) (board.Caller, error) {
	var identity board.Identity
	var err error
	token := bearer(r.Header.Get("Authorization"))
	switch {
	case a.options.Authenticate != nil:
		identity, err = a.options.Authenticate(r.Context(), r)
	case token != "":
		identity, err = a.verifyBearer(r.Context(), token)
	case a.options.WhoIs != nil:
		identity, err = a.tailscaleIdentity(r)
	case a.options.AllowAnonymous:
		identity = anonymousIdentity()
	default:
		return board.Caller{}, httpError(http.StatusUnauthorized, "unauthorized", "a verified bearer token is required")
	}
	if err != nil {
		return board.Caller{}, err
	}
	if identity.Principal.ID == "" {
		return board.Caller{}, httpError(http.StatusUnauthorized, "unauthorized", "credential has no verified principal")
	}
	if a.options.LocalUser != "" && identity.Principal.ID == "local:user:"+a.options.LocalUser {
		identity.Access = fullAccess()
	}
	if identity.Access.Can == nil && a.options.Authorize != nil {
		identity.Access, err = a.options.Authorize(r.Context(), identity)
		if err != nil {
			return board.Caller{}, err
		}
	}
	if identity.Access.Can == nil {
		return board.Caller{}, httpError(http.StatusForbidden, "forbidden", "no authorization policy is configured for this identity")
	}
	if err := applyActingHeaders(r, &identity); err != nil {
		return board.Caller{}, err
	}
	return board.Caller{Identity: identity, Origin: "api"}, nil
}

func (a *authenticator) verifyBearer(ctx context.Context, token string) (board.Identity, error) {
	if a.options.Audience == "" {
		return board.Identity{}, httpError(http.StatusInternalServerError, "misconfigured", "HTTP API audience is required to verify bearer tokens")
	}
	var rawClaims map[string]any
	var verifiedIssuer string
	for _, issuer := range a.options.Issuers {
		claims, err := a.verifyToken(ctx, issuer, token)
		if err == nil {
			rawClaims, verifiedIssuer = claims, issuer.Issuer
			break
		}
	}
	if rawClaims == nil {
		return board.Identity{}, httpError(http.StatusUnauthorized, "unauthorized", "bearer token is invalid, expired, or has the wrong audience")
	}
	var identity board.Identity
	var err error
	if a.options.Identity != nil {
		identity, err = a.options.Identity(verifiedIssuer, rawClaims)
	} else {
		identity, err = defaultIdentity(verifiedIssuer, rawClaims, a.options.Issuers)
	}
	if err != nil {
		return board.Identity{}, err
	}
	if identity.Principal.ID == "" {
		return board.Identity{}, httpError(http.StatusUnauthorized, "unauthorized", "verified token has no supported principal")
	}
	if identity.Access.Can == nil && a.options.Authorize != nil {
		identity.Access, err = a.options.Authorize(ctx, identity)
	}
	if err != nil {
		return board.Identity{}, err
	}
	if issuerIsLocal(verifiedIssuer, a.options.Issuers) {
		identity.Access = fullAccess()
	}
	return identity, nil
}

func (a *authenticator) tailscaleIdentity(r *http.Request) (board.Identity, error) {
	if isCrossSite(r) {
		return board.Identity{}, httpError(http.StatusForbidden, "forbidden", "cross-site requests cannot use the Tailscale identity")
	}
	who, err := a.options.WhoIs(r.Context(), r.RemoteAddr)
	if err != nil || who.Login == "" {
		return board.Identity{}, httpError(http.StatusUnauthorized, "unauthorized", "Tailscale did not identify this caller")
	}
	if header := r.Header.Get("Tailscale-User-Login"); header != "" && !strings.EqualFold(header, who.Login) {
		return board.Identity{}, httpError(http.StatusUnauthorized, "unauthorized", "Tailscale identity header does not match WhoIs")
	}
	name := who.Name
	if name == "" {
		name = who.Login
	}
	identity := board.Identity{
		Principal: board.Principal{ID: "tailscale:user:" + strings.ToLower(who.Login), Kind: "person", Handle: who.Login, Name: name},
		Actor:     board.Actor{ID: "tailscale:user:" + strings.ToLower(who.Login), Kind: "person", Handle: who.Login, Name: name},
		Author:    board.Author{ID: "tailscale:user:" + strings.ToLower(who.Login), Principal: "tailscale:user:" + strings.ToLower(who.Login)},
	}
	if a.options.Authorize != nil {
		identity.Access, err = a.options.Authorize(r.Context(), identity)
	}
	if err != nil {
		return board.Identity{}, err
	}
	return identity, nil
}

func (a *authenticator) verifyToken(ctx context.Context, config OIDCIssuer, token string) (map[string]any, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("malformed JWT")
	}
	decode := func(part string, out any) error {
		data, err := base64.RawURLEncoding.DecodeString(part)
		if err != nil {
			return err
		}
		return json.Unmarshal(data, out)
	}
	var header struct {
		Algorithm string `json:"alg"`
		KeyID     string `json:"kid"`
	}
	if err := decode(parts[0], &header); err != nil || header.KeyID == "" {
		return nil, errors.New("invalid JWT header")
	}
	var claims map[string]any
	if err := decode(parts[1], &claims); err != nil {
		return nil, err
	}
	if claims["iss"] != config.Issuer || !audienceMatches(claims["aud"], a.options.Audience) {
		return nil, errors.New("issuer or audience mismatch")
	}
	now := time.Now().Unix()
	exp, ok := number(claims["exp"])
	if !ok || exp <= now {
		return nil, errors.New("JWT expired or has no exp")
	}
	if nbf, exists := claims["nbf"]; exists {
		value, valid := number(nbf)
		if !valid || value > now+30 {
			return nil, errors.New("JWT is not active")
		}
	}
	if sub, ok := claims["sub"].(string); !ok || strings.TrimSpace(sub) == "" {
		return nil, errors.New("JWT has no subject")
	}
	keys, err := a.jwks(ctx, config)
	if err != nil {
		return nil, err
	}
	key, ok := keys[header.KeyID]
	if !ok || !verifySignature(header.Algorithm, key, parts[0]+"."+parts[1], parts[2]) {
		return nil, errors.New("JWT signature is invalid")
	}
	return claims, nil
}

func (a *authenticator) jwks(ctx context.Context, config OIDCIssuer) (map[string]any, error) {
	cache := a.keys[config.Issuer]
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if time.Now().Before(cache.expires) && cache.keys != nil {
		return cache.keys, nil
	}
	jwksURL := config.JWKSURL
	if jwksURL == "" {
		if !strings.HasPrefix(config.Issuer, "https://") {
			return nil, errors.New("OIDC issuer must use HTTPS")
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(config.Issuer, "/")+"/.well-known/openid-configuration", nil)
		if err != nil { return nil, err }
		response, err := http.DefaultClient.Do(request)
		if err != nil { return nil, err }
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK { return nil, fmt.Errorf("OIDC discovery returned %s", response.Status) }
		var discovery struct { Issuer string `json:"issuer"`; JWKSURI string `json:"jwks_uri"` }
		if err := json.NewDecoder(response.Body).Decode(&discovery); err != nil { return nil, err }
		if discovery.Issuer != config.Issuer || !strings.HasPrefix(discovery.JWKSURI, "https://") { return nil, errors.New("OIDC discovery issuer or JWKS URL is invalid") }
		jwksURL = discovery.JWKSURI
	}
	parsed, err := url.Parse(jwksURL)
	if err != nil || parsed.Scheme != "https" && !(parsed.Scheme == "http" && (parsed.Hostname() == "localhost" || net.ParseIP(parsed.Hostname()) != nil && net.ParseIP(parsed.Hostname()).IsLoopback())) {
		return nil, errors.New("OIDC JWKS URL must use HTTPS")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksURL, nil)
	if err != nil { return nil, err }
	response, err := http.DefaultClient.Do(request)
	if err != nil { return nil, err }
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK { return nil, fmt.Errorf("OIDC JWKS returned %s", response.Status) }
	var document struct { Keys []json.RawMessage `json:"keys"` }
	if err := json.NewDecoder(response.Body).Decode(&document); err != nil { return nil, err }
	keys := make(map[string]any, len(document.Keys))
	for _, raw := range document.Keys {
		key, kid, err := decodeJWK(raw)
		if err == nil && kid != "" { keys[kid] = key }
	}
	if len(keys) == 0 { return nil, errors.New("OIDC JWKS contains no usable signing keys") }
	cache.keys, cache.expires = keys, time.Now().Add(5*time.Minute)
	return keys, nil
}

func decodeJWK(raw []byte) (any, string, error) {
	var key struct {
		Kty string `json:"kty"`; Kid string `json:"kid"`; Use string `json:"use"`; Alg string `json:"alg"`
		N string `json:"n"`; E string `json:"e"`; Crv string `json:"crv"`; X string `json:"x"`; Y string `json:"y"`
	}
	if err := json.Unmarshal(raw, &key); err != nil { return nil, "", err }
	if key.Use != "" && key.Use != "sig" { return nil, "", errors.New("not a signing key") }
	decode := func(s string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(s) }
	switch key.Kty {
	case "RSA":
		n, err := decode(key.N); if err != nil { return nil, "", err }
		e, err := decode(key.E); if err != nil { return nil, "", err }
		exponent := 0; for _, b := range e { exponent = exponent<<8 | int(b) }
		if exponent < 3 { return nil, "", errors.New("invalid RSA exponent") }
		return &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: exponent}, key.Kid, nil
	case "EC":
		var curve ellipticCurve
		switch key.Crv { case "P-256": curve = p256{}; case "P-384": curve = p384{}; case "P-521": curve = p521{}; default: return nil, "", errors.New("unsupported EC curve") }
		x, err := decode(key.X); if err != nil { return nil, "", err }
		y, err := decode(key.Y); if err != nil { return nil, "", err }
		return &ecdsa.PublicKey{Curve: curve.Curve(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}, key.Kid, nil
	case "OKP":
		if key.Crv != "Ed25519" { return nil, "", errors.New("unsupported OKP curve") }
		x, err := decode(key.X); if err != nil || len(x) != ed25519.PublicKeySize { return nil, "", errors.New("invalid Ed25519 key") }
		return ed25519.PublicKey(x), key.Kid, nil
	default:
		return nil, "", errors.New("unsupported JWK type")
	}
}

// Small curve wrappers keep JWK parsing limited to the named NIST curves.
type ellipticCurve interface { Curve() elliptic.Curve }
type p256 struct{}; func (p256) Curve() elliptic.Curve { return elliptic.P256() }
type p384 struct{}; func (p384) Curve() elliptic.Curve { return elliptic.P384() }
type p521 struct{}; func (p521) Curve() elliptic.Curve { return elliptic.P521() }

func verifySignature(algorithm string, key any, signed, encoded string) bool {
	signature, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil { return false }
	var digest []byte
	var hash crypto.Hash
	switch algorithm {
	case "RS256", "ES256": sum := sha256.Sum256([]byte(signed)); digest, hash = sum[:], crypto.SHA256
	case "RS384", "ES384": sum := sha512.Sum384([]byte(signed)); digest, hash = sum[:], crypto.SHA384
	case "RS512", "ES512": sum := sha512.Sum512([]byte(signed)); digest, hash = sum[:], crypto.SHA512
	case "EdDSA": pub, ok := key.(ed25519.PublicKey); return ok && ed25519.Verify(pub, []byte(signed), signature)
	default: return false
	}
	switch public := key.(type) {
	case *rsa.PublicKey:
		return strings.HasPrefix(algorithm, "RS") && rsa.VerifyPKCS1v15(public, hash, digest, signature) == nil
	case *ecdsa.PublicKey:
		if !strings.HasPrefix(algorithm, "ES") || len(signature)%2 != 0 { return false }
		n := len(signature)/2
		return ecdsa.Verify(public, digest, new(big.Int).SetBytes(signature[:n]), new(big.Int).SetBytes(signature[n:]))
	default: return false
	}
}

func defaultIdentity(issuer string, claims map[string]any, issuers []OIDCIssuer) (board.Identity, error) {
	sub, _ := claims["sub"].(string)
	kind, principalID, handle := "workflow", "", sub
	if issuerIsLocal(issuer, issuers) {
		kind, principalID = "person", "local:user:"+sub
	} else if strings.HasPrefix(issuer, "https://oidc.vercel.com") {
		if user, ok := claims["user_id"].(string); ok && user != "" {
			kind, principalID, handle = "person", "vercel:user:"+user, user
		} else {
			project, _ := claims["project_id"].(string); env, _ := claims["environment"].(string)
			if project == "" || env == "" { return board.Identity{}, errors.New("Vercel token lacks project_id or environment") }
			kind, principalID, handle = "deployment", "vercel:project:"+project+":"+env, project
		}
	} else if issuer == "https://token.actions.githubusercontent.com" {
		repo, _ := claims["repository_id"].(string)
		if repo == "" { return board.Identity{}, errors.New("GitHub token lacks repository_id") }
		kind, principalID, handle = "workflow", "github:repo:"+repo, fmt.Sprint(claims["repository"])
	} else {
		u, err := url.Parse(issuer); if err != nil { return board.Identity{}, err }
		principalID = "oidc:" + strings.ReplaceAll(strings.ReplaceAll(u.Host+strings.TrimSuffix(u.Path, "/"), "%", "%25"), ":", "%3A") + ":" + sub
	}
	actor := board.Actor{ID: principalID, Kind: kind, Handle: handle, Name: handle}
	return board.Identity{Principal: board.Principal{ID: principalID, Kind: kind, Handle: handle, Name: handle}, Actor: actor, Author: board.Author{ID: principalID, Principal: principalID}}, nil
}

func issuerIsLocal(issuer string, issuers []OIDCIssuer) bool { for _, item := range issuers { if item.Issuer == issuer { return item.Local } }; return false }
func bearer(header string) string { fields := strings.Fields(header); if len(fields) == 2 && strings.EqualFold(fields[0], "Bearer") { return fields[1] }; return "" }
func audienceMatches(value any, expected string) bool { switch v := value.(type) { case string: return v == expected; case []any: for _, item := range v { if item == expected { return true } }; return false; default: return false } }
func number(value any) (int64, bool) { switch v := value.(type) { case float64: return int64(v), v == float64(int64(v)); case json.Number: n, err := v.Int64(); return n, err == nil; default: return 0, false } }
func anonymousIdentity() board.Identity { p := board.Principal{ID:"local:user:anonymous", Kind:"person", Handle:"anonymous", Name:"anonymous"}; return board.Identity{Principal:p, Actor:board.Actor{ID:p.ID,Kind:p.Kind,Handle:p.Handle,Name:p.Name}, Author:board.Author{ID:p.ID,Principal:p.ID},Access:fullAccess()} }
func fullAccess() board.Access { return board.Access{Can:map[string][]board.Permission{"*":{board.PermissionRead,board.PermissionPost,board.PermissionReact,board.PermissionLabel,board.PermissionSync,board.PermissionManage}}} }
func httpError(status int, code, message string) error { return &board.Error{Status:status,Code:code,Message:message} }

func applyActingHeaders(r *http.Request, identity *board.Identity) error {
	profileHeader, asHeader := r.Header.Get("X-Board-Profile"), r.Header.Get("X-Board-As")
	if profileHeader != "" && asHeader != "" { return httpError(http.StatusBadRequest,"invalid_profile","send one of X-Board-Profile or X-Board-As") }
	profile, avatar := "", ""
	if asHeader != "" {
		parts := strings.Split(asHeader, " via ")
		if len(parts) != 2 || !validProfile(parts[0]) { return httpError(http.StatusBadRequest,"invalid_profile","X-Board-As looks like `agent via user`") }
		user := strings.TrimSpace(parts[1])
		if user != identity.Principal.Handle && user != identity.Principal.ID && user != identity.Actor.Name { return httpError(http.StatusForbidden,"forbidden","X-Board-As must name the verified user") }
		profile, avatar = parts[0], ""
		via := user
		identity.Actor.Via = &via
	} else if profileHeader != "" {
		var err error
		profile, avatar, err = parseProfile(profileHeader)
		if err != nil { return httpError(http.StatusBadRequest,"invalid_profile",err.Error()) }
	}
	if profile == "" { return nil }
	if !validProfile(profile) { return httpError(http.StatusBadRequest,"invalid_profile","profile starts with a letter and uses up to 32 letters, numbers, and hyphens") }
	if avatar != "" { u, err := url.Parse(avatar); if err != nil || !(u.Scheme == "https" || u.Scheme == "http" && (u.Hostname()=="localhost" || u.Hostname()=="127.0.0.1")) { return httpError(http.StatusBadRequest,"invalid_profile","avatar must be an https URL, or http on localhost") } }
	name := profile
	actorID := identity.Principal.ID + "+" + strings.ToLower(profile)
	identity.Actor.ID, identity.Actor.Handle, identity.Actor.Name, identity.Actor.Kind = actorID, strings.ToLower(profile), name, identity.Principal.Kind
	identity.Actor.Avatar = nil
	if avatar != "" { identity.Actor.Avatar = &avatar }
	identity.Author = board.Author{ID:actorID,Principal:identity.Principal.ID,Profile:&profile}
	return nil
}

func parseProfile(value string) (string,string,error) {
	value = strings.TrimSpace(value)
	name := value
	avatar := ""
	if i := strings.IndexByte(value, ';'); i >= 0 {
		name = strings.TrimSpace(value[:i])
		params := strings.Split(value[i+1:], ";")
		for _, parameter := range params { key, val, ok := strings.Cut(strings.TrimSpace(parameter), "="); if !ok { continue }; if key == "avatar" { val = strings.TrimSpace(val); if len(val)<2 || val[0]!='"' || val[len(val)-1]!='"' { return "","",errors.New("avatar parameter must be a quoted URL") }; avatar = strings.ReplaceAll(strings.ReplaceAll(val[1:len(val)-1], `\"`, `"`), `\\`, `\`) } }
	} else if strings.HasPrefix(name, `"`) && strings.HasSuffix(name, `"`) && len(name)>1 { name = name[1:len(name)-1] }
	return name,avatar,nil
}
func validProfile(name string) bool { if len(name)<1 || len(name)>32 || !(name[0]>='A'&&name[0]<='Z'||name[0]>='a'&&name[0]<='z') { return false }; for _,r:=range name[1:] { if !(r>='A'&&r<='Z'||r>='a'&&r<='z'||r>='0'&&r<='9'||r=='-') {return false} }; return true }
func isCrossSite(r *http.Request) bool { if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"),"cross-site") { return true }; origin:=r.Header.Get("Origin"); if origin=="" {return false}; u,err:=url.Parse(origin); if err!=nil || u.Host=="" || u.User!=nil || u.Path!="" || u.RawQuery!="" || u.Fragment!="" {return true}; return !strings.EqualFold(strings.TrimSuffix(u.Host,"."),strings.TrimSuffix(r.Host,".")) }
