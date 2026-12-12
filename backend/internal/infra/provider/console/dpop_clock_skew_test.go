package console

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	egressdomain "github.com/chenyme/grok2api/backend/internal/domain/egress"
)

func TestDPoPClockSkewFromDateHeaderAlwaysUsable(t *testing.T) {
	local := time.Date(2026, 8, 5, 17, 0, 0, 0, time.UTC)

	if got := dpopClockSkewFromDateHeader("", local, local); got != 0 {
		t.Fatalf("empty Date skew = %v, want 0", got)
	}
	if got := dpopClockSkewFromDateHeader("not-a-date", local, local); got != 0 {
		t.Fatalf("bad Date skew = %v, want 0", got)
	}

	server := local.Add(-80 * time.Second)
	got := dpopClockSkewFromDateHeader(server.Format(http.TimeFormat), local, local)
	if got != -80*time.Second {
		t.Fatalf("skew = %v, want -80s", got)
	}

	server = local.Add(90 * time.Second)
	got = dpopClockSkewFromDateHeader(server.Format(http.TimeFormat), local, local)
	if got != 90*time.Second {
		t.Fatalf("skew = %v, want 90s", got)
	}
}

func TestDPoPProofIATAppliesSessionClockSkew(t *testing.T) {
	local := time.Date(2026, 8, 5, 17, 0, 0, 0, time.UTC)
	session := dpopSession{clockSkew: -80 * time.Second}
	if got := dpopProofIAT(session, local); got != local.Add(-80*time.Second).Unix() {
		t.Fatalf("iat = %d, want skewed", got)
	}
	if got := dpopProofIAT(dpopSession{}, local); got != local.Unix() {
		t.Fatalf("zero skew iat = %d, want %d", got, local.Unix())
	}
}

func TestFetchDPoPSessionStoresClockSkewFromDateHeader(t *testing.T) {
	var sawIAT int64
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch {
		case request.URL.Path == "/v1/dpop/token":
			// Keep skew inside verifyTestDPoPProof's ±1m iat window.
			serverNow := time.Now().UTC().Add(-30 * time.Second)
			writer.Header().Set("Date", serverNow.Format(http.TimeFormat))
			if !serveTestDPoPToken(t, writer, request) {
				t.Fatalf("expected dpop token path")
			}
		case request.URL.Path == "/v1/usage":
			proof := strings.TrimSpace(request.Header.Get("DPoP"))
			parts := strings.Split(proof, ".")
			if len(parts) != 3 {
				t.Fatalf("bad DPoP proof")
			}
			payload, err := base64.RawURLEncoding.DecodeString(parts[1])
			if err != nil {
				t.Fatalf("decode proof payload: %v", err)
			}
			var claims map[string]any
			if err := json.Unmarshal(payload, &claims); err != nil {
				t.Fatalf("unmarshal proof claims: %v", err)
			}
			switch v := claims["iat"].(type) {
			case float64:
				sawIAT = int64(v)
			case json.Number:
				sawIAT, _ = v.Int64()
			default:
				t.Fatalf("iat type = %T", claims["iat"])
			}
			if request.Header.Get("Authorization") == "" || proof == "" {
				t.Fatalf("missing DPoP auth headers")
			}
			writer.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(writer, `{}`)
		default:
			http.NotFound(writer, request)
		}
	}))
	t.Cleanup(server.Close)

	adapter, credential := newConsoleTestAdapter(t, server.URL)
	lease, err := adapter.egress.AcquireCredential(t.Context(), egressdomain.ScopeConsole, credential)
	if err != nil {
		t.Fatal(err)
	}
	response, err := adapter.doDPoPRequest(t.Context(), credential, "test-sso", lease, http.MethodGet, server.URL+"/v1/usage", nil, "application/json")
	lease.Release()
	if err != nil {
		t.Fatalf("DPoP request: %v", err)
	}
	_ = response.Body.Close()

	var sawSkew time.Duration
	adapter.dpop.mu.Lock()
	for _, entry := range adapter.dpop.sessions {
		sawSkew = entry.session.clockSkew
		break
	}
	adapter.dpop.mu.Unlock()
	if sawSkew > -20*time.Second || sawSkew < -40*time.Second {
		t.Fatalf("session clockSkew = %v, want about -30s", sawSkew)
	}
	if sawIAT == 0 {
		t.Fatal("did not capture iat")
	}
	localNow := time.Now().UTC().Unix()
	if delta := localNow - sawIAT; delta < 15 || delta > 45 {
		t.Fatalf("iat skew vs local: local=%d iat=%d delta=%d, want ~30s", localNow, sawIAT, delta)
	}
}

func TestFetchDPoPSessionKeepsExpiryOnLocalClock(t *testing.T) {
	for _, tc := range []struct {
		name      string
		skew      time.Duration
		jwtTTL    time.Duration
		expiresIn int64
		wantTTL   time.Duration
		wantError string
	}{
		{name: "server clock behind", skew: -6 * time.Minute, jwtTTL: 5 * time.Minute, expiresIn: 300, wantTTL: 5 * time.Minute},
		{name: "JWT expiry is sooner", skew: 2 * time.Minute, jwtTTL: 90 * time.Second, expiresIn: 300, wantTTL: 90 * time.Second},
		{name: "expires_in caps cache TTL", skew: 2 * time.Minute, jwtTTL: 8 * time.Minute, expiresIn: 300, wantTTL: 5 * time.Minute},
		{name: "already expired on server clock", skew: 2 * time.Minute, jwtTTL: -30 * time.Second, expiresIn: 300, wantError: "已过期或即将过期"},
		{name: "duration overflow", jwtTTL: 5 * time.Minute, expiresIn: (1 << 55) + 300, wantError: "有效期无效"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/dpop/token" {
					t.Errorf("unexpected token request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				var payload struct {
					JWK dpopJWK `json:"jwk"`
				}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Errorf("decode token request: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				thumbprint, err := dpopJWKThumbprint(payload.JWK)
				if err != nil {
					t.Errorf("JWK thumbprint: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				serverNow := time.Now().Add(tc.skew).UTC().Truncate(time.Second)
				w.Header().Set("Date", serverNow.Format(http.TimeFormat))
				claims, _ := json.Marshal(map[string]any{
					"exp": serverNow.Add(tc.jwtTTL).Unix(), "cnf": map[string]string{"jkt": thumbprint},
				})
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token": "test-header." + base64.RawURLEncoding.EncodeToString(claims) + ".test-signature",
					"token_type":   "DPoP", "expires_in": tc.expiresIn,
				})
			}))
			defer server.Close()

			adapter, credential := newConsoleTestAdapter(t, server.URL)
			lease, err := adapter.egress.AcquireCredential(t.Context(), egressdomain.ScopeConsole, credential)
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Release()
			session, err := adapter.fetchDPoPSession(t.Context(), "test-sso", lease)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("mint error = %v, want %q", err, tc.wantError)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if ttl := time.Until(session.expiresAt); ttl < tc.wantTTL-5*time.Second || ttl > tc.wantTTL+2*time.Second {
				t.Fatalf("cached TTL = %v, want approximately %v", ttl, tc.wantTTL)
			}
		})
	}
}

func TestApplyDPoPAuthorizationUsesClockSkewInIAT(t *testing.T) {
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	access := "test-access-token"
	session := dpopSession{
		accessToken: access,
		privateKey:  privateKey,
		publicJWK:   publicDPoPJWK(&privateKey.PublicKey),
		clockSkew:   -80 * time.Second,
	}
	request := httptest.NewRequest(http.MethodGet, "https://console.x.ai/v1/usage", nil)
	if err := applyDPoPAuthorization(request, session); err != nil {
		t.Fatal(err)
	}
	proof := request.Header.Get("DPoP")
	parts := strings.Split(proof, ".")
	payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims map[string]any
	_ = json.Unmarshal(payload, &claims)
	iat := int64(claims["iat"].(float64))
	want := time.Now().UTC().Add(-80 * time.Second).Unix()
	if iat < want-2 || iat > want+2 {
		t.Fatalf("iat = %d, want ~%d", iat, want)
	}
	digest := sha256.Sum256([]byte(access))
	if claims["ath"] != base64.RawURLEncoding.EncodeToString(digest[:]) {
		t.Fatalf("ath mismatch: %#v", claims["ath"])
	}
}
