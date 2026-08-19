package sdk

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestBuildLoginURLUsesDefaultResponseType(t *testing.T) {
	cfg := FrontendConfig{
		ClientID:    "client-123",
		RedirectURI: "https://app.example.com/callback",
	}

	loginURL, err := BuildLoginURL(cfg, LoginParams{State: "state-abc"})
	if err != nil {
		t.Fatalf("BuildLoginURL returned error: %v", err)
	}

	parsed, err := url.Parse(loginURL)
	if err != nil {
		t.Fatalf("url.Parse returned error: %v", err)
	}

	if got, want := parsed.Scheme, "https"; got != want {
		t.Fatalf("scheme = %q, want %q", got, want)
	}
	if got, want := parsed.Host, "altscodex.com"; got != want {
		t.Fatalf("host = %q, want %q", got, want)
	}
	if got, want := parsed.Path, "/oauth/login"; got != want {
		t.Fatalf("path = %q, want %q", got, want)
	}
	if got, want := parsed.Query().Get("client_id"), "client-123"; got != want {
		t.Fatalf("client_id = %q, want %q", got, want)
	}
	if got, want := parsed.Query().Get("redirect_uri"), "https://app.example.com/callback"; got != want {
		t.Fatalf("redirect_uri = %q, want %q", got, want)
	}
	if got, want := parsed.Query().Get("response_type"), "code"; got != want {
		t.Fatalf("response_type = %q, want %q", got, want)
	}
	if got, want := parsed.Query().Get("state"), "state-abc"; got != want {
		t.Fatalf("state = %q, want %q", got, want)
	}
}

func TestGenerateStateReturnsDistinctNonEmptyValues(t *testing.T) {
	first, err := GenerateState()
	if err != nil {
		t.Fatalf("GenerateState first call returned error: %v", err)
	}
	second, err := GenerateState()
	if err != nil {
		t.Fatalf("GenerateState second call returned error: %v", err)
	}

	if first == "" {
		t.Fatal("first generated state is empty")
	}
	if second == "" {
		t.Fatal("second generated state is empty")
	}
	if first == second {
		t.Fatalf("generated states must differ, both were %q", first)
	}
}

func TestNewBackendRequiresMandatoryFields(t *testing.T) {
	_, err := NewBackend(BackendConfig{})
	if err == nil {
		t.Fatal("NewBackend should reject missing configuration")
	}
}

func TestGetSlotInfoUsesResponseTypeAndResolvesAfterCallback(t *testing.T) {
	t.Parallel()

	authorizeCalls := make(chan url.Values, 1)
	tokenBodies := make(chan map[string]any, 1)

	authServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/oauth-meta/authorize":
			authorizeCalls <- r.URL.Query()
			if got, want := r.Header.Get("Authorization"), "Bearer jwt-123"; got != want {
				t.Errorf("Authorization header = %q, want %q", got, want)
			}
			w.Header().Set("Content-Type", "application/json")
			// 실서버 성공 응답은 message 에 슬롯 처리 결과 객체를 싣는다.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"message": map[string]any{
					"res":            true,
					"status_code":    11,
					"status_msg":     "완전히_확정된_기존슬롯",
					"account_num":    1,
					"transfer_count": 0,
					"created_at":     "2026-08-19T00:00:00.000Z",
				},
				"data": "jwt-123",
			})
		case "/v1/oauth-meta/get_token":
			defer r.Body.Close()
			var payload map[string]any
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatalf("decode get_token payload: %v", err)
			}
			tokenBodies <- payload

			user, pass, ok := basicAuthParts(r.Header.Get("Authorization"))
			if !ok {
				t.Fatalf("missing valid basic auth header")
			}
			if user != "client-123" || pass != "secret-456" {
				t.Fatalf("basic auth = %q/%q, want client-123/secret-456", user, pass)
			}

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"code":    1,
				"msg":     "Token 기발급 보넴",
				"data": []map[string]any{{
					"id":              "slot-1",
					"access_token":    "slot-token",
					"content_address": "0xabc",
					"token_nickname":  "main-slot",
					"tr_cnt":          7,
					"code":            "code-789",
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer authServer.Close()

	backend, err := NewBackend(BackendConfig{
		AuthServerURL: authServer.URL,
		ClientID:      "client-123",
		ClientSecret:  "secret-456",
		RedirectURI:   "https://app.example.com/getinfo",
	})
	if err != nil {
		t.Fatalf("NewBackend returned error: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	resultCh := make(chan struct {
		slot SlotInfo
		err  error
	}, 1)

	go func() {
		slot, err := backend.GetSlotInfo(ctx, "jwt-123", AuthorizeOptions{Timeout: time.Second})
		resultCh <- struct {
			slot SlotInfo
			err  error
		}{slot: slot, err: err}
	}()

	query := <-authorizeCalls
	// 원본 JS SDK 의 "respose_type" 오타는 DeOAuth 서버 계약이므로 양쪽 SDK 가 모두 보존한다.
	// 따라서 authorize 쿼리에는 typo 가 들어가고 정상 스펠링은 들어가지 않아야 한다.
	if got, want := query.Get("respose_type"), "code"; got != want {
		t.Fatalf("respose_type = %q, want %q (DeOAuth server contract preserves the typo)", got, want)
	}
	if got := query.Get("response_type"); got != "" {
		t.Fatalf("response_type (correct spelling) should be absent, got %q", got)
	}
	state := query.Get("state")
	if state == "" {
		t.Fatal("state should not be empty")
	}

	req := httptest.NewRequest(http.MethodPost, "/getinfo?state="+url.QueryEscape(state)+"&success=1&code=code-789", nil)
	rec := httptest.NewRecorder()
	backend.HandleCallback(rec, req)

	if got, want := rec.Code, http.StatusOK; got != want {
		t.Fatalf("callback status = %d, want %d", got, want)
	}

	result := <-resultCh
	if result.err != nil {
		t.Fatalf("GetSlotInfo returned error: %v", result.err)
	}
	if got, want := result.slot.ID, "slot-1"; got != want {
		t.Fatalf("slot.ID = %q, want %q", got, want)
	}
	if got, want := result.slot.AccessToken, "slot-token"; got != want {
		t.Fatalf("slot.AccessToken = %q, want %q", got, want)
	}

	body := <-tokenBodies
	if got, want := body["grant_type"], "code"; got != want {
		t.Fatalf("grant_type = %v, want %q", got, want)
	}
	if got, want := body["redirect_uri"], "https://app.example.com/getinfo"; got != want {
		t.Fatalf("redirect_uri = %v, want %q", got, want)
	}
}

func TestRefreshTokensPostsServerSidePayload(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got, want := r.URL.Path, "/oauth/token/refresh"; got != want {
			t.Fatalf("path = %q, want %q", got, want)
		}
		defer r.Body.Close()

		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode refresh payload: %v", err)
		}
		if got, want := payload["client_secret"], "secret-456"; got != want {
			t.Fatalf("client_secret = %v, want %q", got, want)
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success":       true,
			"access_token":  "new-access",
			"refresh_token": "new-refresh",
			"code":          "new-code",
		})
	}))
	defer server.Close()

	backend, err := NewBackend(BackendConfig{
		AuthServerURL: server.URL,
		ClientID:      "client-123",
		ClientSecret:  "secret-456",
		RedirectURI:   "https://app.example.com/getinfo",
	})
	if err != nil {
		t.Fatalf("NewBackend returned error: %v", err)
	}

	tokens, err := backend.RefreshTokens(context.Background(), RefreshOptions{
		RefreshToken: "refresh-123",
		Code:         "code-789",
	})
	if err != nil {
		t.Fatalf("RefreshTokens returned error: %v", err)
	}

	if got, want := tokens.AccessToken, "new-access"; got != want {
		t.Fatalf("AccessToken = %q, want %q", got, want)
	}
	if got, want := tokens.RefreshToken, "new-refresh"; got != want {
		t.Fatalf("RefreshToken = %q, want %q", got, want)
	}
}

func TestLogoutSendsBearerToken(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got, want := r.URL.Path, "/oauth/logout"; got != want {
			t.Fatalf("path = %q, want %q", got, want)
		}
		if got, want := r.Header.Get("Authorization"), "Bearer jwt-logout"; got != want {
			t.Fatalf("Authorization = %q, want %q", got, want)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	backend, err := NewBackend(BackendConfig{
		AuthServerURL: server.URL,
		ClientID:      "client-123",
		ClientSecret:  "secret-456",
		RedirectURI:   "https://app.example.com/getinfo",
	})
	if err != nil {
		t.Fatalf("NewBackend returned error: %v", err)
	}

	if err := backend.Logout(context.Background(), "jwt-logout"); err != nil {
		t.Fatalf("Logout returned error: %v", err)
	}
}

func TestHandleCallbackUsesDetachedContextForExchange(t *testing.T) {
	t.Parallel()

	authServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/oauth-meta/authorize":
			redirectURI := r.URL.Query().Get("redirect_uri")
			state := r.URL.Query().Get("state")
			go func() {
				_, _ = http.Post(redirectURI+"?state="+url.QueryEscape(state)+"&success=1&code=server-code", "application/json", strings.NewReader("{}"))
			}()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
		case "/v1/oauth-meta/get_token":
			select {
			case <-r.Context().Done():
				t.Fatal("token exchange context was canceled before request completed")
			default:
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"code":    1,
				"msg":     "Token 발급",
				"data": []map[string]any{{
					"id":              "slot-detached",
					"access_token":    "detached-access-token",
					"content_address": "0xdetached",
					"token_nickname":  "detached-slot",
					"tr_cnt":          2,
					"code":            "server-code",
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer authServer.Close()

	backend, err := NewBackend(BackendConfig{
		AuthServerURL: authServer.URL,
		ClientID:      "client-123",
		ClientSecret:  "secret-456",
		RedirectURI:   "http://127.0.0.1:19999/callback",
	})
	if err != nil {
		t.Fatalf("NewBackend returned error: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/callback", backend.HandleCallback)
	callbackServer := httptest.NewServer(mux)
	defer callbackServer.Close()

	backend.redirectURI = callbackServer.URL + "/callback"

	slot, err := backend.GetSlotInfo(context.Background(), "jwt-detached", AuthorizeOptions{Timeout: time.Second})
	if err != nil {
		t.Fatalf("GetSlotInfo returned error: %v", err)
	}
	if got, want := slot.ID, "slot-detached"; got != want {
		t.Fatalf("slot.ID = %q, want %q", got, want)
	}
}

// 실서버(A서버 OAUTH) 봉투 파싱 회귀 테스트.
// 봉투 code 는 숫자이고, data[0].id 는 신규 발급 경로에서 숫자(handleId),
// 기발급 경로에서는 TypeORM 이 bigint 를 직렬화한 문자열로 내려온다.
// 두 경우 모두 SlotInfo.ID(string)로 손실 없이 매핑돼야 한다.
func TestExchangeCodeParsesRealServerEnvelope(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		id     any
		wantID string
	}{
		// 신규 발급 경로: generateHandleId() 가 만든 19자리 JS number 가 그대로 직렬화된다.
		{name: "새 토큰 발급 - 숫자 handleId", id: json.RawMessage("1755590400000123"), wantID: "1755590400000123"},
		// 기발급 경로: metaData.handleId(MySQL bigint)를 TypeORM 이 문자열로 준다.
		{name: "기발급 토큰 - 문자열 handleId", id: "1755590400000123", wantID: "1755590400000123"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"success": true,
					"code":    1,
					"msg":     "Token 발급",
					"data": []map[string]any{{
						"code":            "code-789",
						"access_token":    "real-access-token",
						"id":              tc.id,
						"content_address": "0xreal",
						"token_nickname":  "NONAME",
						"tr_cnt":          0,
					}},
				})
			}))
			defer server.Close()

			backend, err := NewBackend(BackendConfig{
				AuthServerURL: server.URL,
				ClientID:      "client-123",
				ClientSecret:  "secret-456",
				RedirectURI:   "https://app.example.com/getinfo",
			})
			if err != nil {
				t.Fatalf("NewBackend returned error: %v", err)
			}

			slot, err := backend.ExchangeCode(context.Background(), "code-789")
			if err != nil {
				t.Fatalf("ExchangeCode returned error: %v", err)
			}

			if got, want := slot.ID, tc.wantID; got != want {
				t.Fatalf("slot.ID = %q, want %q", got, want)
			}
			if got, want := slot.AccessToken, "real-access-token"; got != want {
				t.Fatalf("slot.AccessToken = %q, want %q", got, want)
			}
			if got, want := slot.Code, "code-789"; got != want {
				t.Fatalf("slot.Code = %q, want %q", got, want)
			}
			if got, want := slot.ContentAddress, "0xreal"; got != want {
				t.Fatalf("slot.ContentAddress = %q, want %q", got, want)
			}
		})
	}
}

// 오류 봉투(success:false, 숫자 code, 빈 data)는 빈 SlotInfo 가 아니라 error 로 나와야 한다.
func TestExchangeCodeReturnsErrorForFailureEnvelope(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": false,
			"code":    570,
			"msg":     "등록되지않은 코드",
			"data":    []map[string]any{},
		})
	}))
	defer server.Close()

	backend, err := NewBackend(BackendConfig{
		AuthServerURL: server.URL,
		ClientID:      "client-123",
		ClientSecret:  "secret-456",
		RedirectURI:   "https://app.example.com/getinfo",
	})
	if err != nil {
		t.Fatalf("NewBackend returned error: %v", err)
	}

	_, err = backend.ExchangeCode(context.Background(), "code-789")
	if err == nil {
		t.Fatal("ExchangeCode should fail on an error envelope")
	}
	if !strings.Contains(err.Error(), "570") {
		t.Fatalf("error should carry the server code 570, got %q", err)
	}
	if !strings.Contains(err.Error(), "등록되지않은 코드") {
		t.Fatalf("error should carry the server msg, got %q", err)
	}
}

// authorize 실패 응답의 code 는 문자열이므로 봉투 code(숫자)와 다르게 다뤄져야 한다.
func TestAuthorizeSurfacesStringCodeAndMessage(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": false,
			"code":    "EXPIRED_TOKEN",
			"message": "만료된 토큰",
		})
	}))
	defer server.Close()

	backend, err := NewBackend(BackendConfig{
		AuthServerURL: server.URL,
		ClientID:      "client-123",
		ClientSecret:  "secret-456",
		RedirectURI:   "https://app.example.com/getinfo",
	})
	if err != nil {
		t.Fatalf("NewBackend returned error: %v", err)
	}

	_, err = backend.GetSlotInfo(context.Background(), "jwt-expired", AuthorizeOptions{Timeout: time.Second})
	if err == nil {
		t.Fatal("GetSlotInfo should fail when authorize rejects the JWT")
	}
	if !strings.Contains(err.Error(), "EXPIRED_TOKEN") {
		t.Fatalf("error should carry the authorize code, got %q", err)
	}
}

// 프로덕션 사이드카 500 회귀 테스트.
// authorize 성공 응답의 message 는 문자열이 아니라 슬롯 처리 결과 객체다.
// v0.1.1 은 이 필드를 string 으로 선언해
// "json: cannot unmarshal object into Go struct field authorizeResponse.message of type string"
// 로 로그인 전 구간이 깨졌다.
func TestAuthorizeAcceptsObjectMessage(t *testing.T) {
	t.Parallel()

	authServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/oauth-meta/authorize":
			redirectURI := r.URL.Query().Get("redirect_uri")
			state := r.URL.Query().Get("state")
			go func() {
				_, _ = http.Post(redirectURI+"?state="+url.QueryEscape(state)+"&success=1&code=obj-code", "application/json", strings.NewReader("{}"))
			}()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"message": map[string]any{
					"res":            true,
					"status_code":    22,
					"status_msg":     "최초계정생성-SCOPE동의필요",
					"account_num":    1,
					"transfer_count": 0,
					"created_at":     "2026-08-19T00:00:00.000Z",
				},
				"data": "jwt-object-message",
			})
		case "/v1/oauth-meta/get_token":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"code":    1,
				"msg":     "Token 발급",
				"data": []map[string]any{{
					"code":            "obj-code",
					"access_token":    "obj-access-token",
					"id":              1755590400000123,
					"content_address": "0xobj",
					"token_nickname":  "NONAME",
					"tr_cnt":          0,
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer authServer.Close()

	backend, err := NewBackend(BackendConfig{
		AuthServerURL: authServer.URL,
		ClientID:      "client-123",
		ClientSecret:  "secret-456",
		RedirectURI:   "http://127.0.0.1:19998/callback",
	})
	if err != nil {
		t.Fatalf("NewBackend returned error: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/callback", backend.HandleCallback)
	callbackServer := httptest.NewServer(mux)
	defer callbackServer.Close()

	backend.redirectURI = callbackServer.URL + "/callback"

	slot, err := backend.GetSlotInfo(context.Background(), "jwt-obj", AuthorizeOptions{Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("GetSlotInfo returned error: %v", err)
	}
	if got, want := slot.ID, "1755590400000123"; got != want {
		t.Fatalf("slot.ID = %q, want %q", got, want)
	}
	if got, want := slot.AccessToken, "obj-access-token"; got != want {
		t.Fatalf("slot.AccessToken = %q, want %q", got, want)
	}
}

// success:true 인데 message 가 boolean false 인 경로는 콜백이 오지 않는다.
// 타임아웃까지 기다리지 않고 즉시 실패해야 한다.
func TestAuthorizeRejectsFalseMessage(t *testing.T) {
	t.Parallel()

	authServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"message": false,
			"data":    "jwt-123",
		})
	}))
	defer authServer.Close()

	backend, err := NewBackend(BackendConfig{
		AuthServerURL: authServer.URL,
		ClientID:      "client-123",
		ClientSecret:  "secret-456",
		RedirectURI:   "https://app.example.com/getinfo",
	})
	if err != nil {
		t.Fatalf("NewBackend returned error: %v", err)
	}

	start := time.Now()
	_, err = backend.GetSlotInfo(context.Background(), "jwt-123", AuthorizeOptions{Timeout: 30 * time.Second})
	if err == nil {
		t.Fatal("GetSlotInfo should fail when the server returns message:false")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("should fail fast instead of waiting for the callback timeout, took %v", elapsed)
	}
	if !strings.Contains(err.Error(), "rejected by server") {
		t.Fatalf("error should explain the server rejection, got %q", err)
	}
}

// message 가 객체로 온 실패 응답에서는 status_msg 를 사유로 노출해야 한다.
func TestAuthorizeSurfacesObjectStatusMsgOnFailure(t *testing.T) {
	t.Parallel()

	authServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": false,
			"code":    "AUTHORIZE_ERROR",
			"message": map[string]any{
				"res":         false,
				"status_code": 99,
				"status_msg":  "슬롯_검증_실패",
			},
		})
	}))
	defer authServer.Close()

	backend, err := NewBackend(BackendConfig{
		AuthServerURL: authServer.URL,
		ClientID:      "client-123",
		ClientSecret:  "secret-456",
		RedirectURI:   "https://app.example.com/getinfo",
	})
	if err != nil {
		t.Fatalf("NewBackend returned error: %v", err)
	}

	_, err = backend.GetSlotInfo(context.Background(), "jwt-123", AuthorizeOptions{Timeout: time.Second})
	if err == nil {
		t.Fatal("GetSlotInfo should fail when authorize returns success:false")
	}
	if !strings.Contains(err.Error(), "AUTHORIZE_ERROR") {
		t.Fatalf("error should carry the authorize code, got %q", err)
	}
	if !strings.Contains(err.Error(), "슬롯_검증_실패") {
		t.Fatalf("error should carry status_msg as the reason, got %q", err)
	}
}

func basicAuthParts(header string) (string, string, bool) {
	const prefix = "Basic "
	if !strings.HasPrefix(header, prefix) {
		return "", "", false
	}

	decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(header, prefix))
	if err != nil {
		return "", "", false
	}
	parts := strings.SplitN(string(decoded), ":", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	return parts[0], parts[1], true
}
